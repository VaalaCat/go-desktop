// Package cliconfig resolves host CLI options, not SDK configuration. It
// reuses each command's flag definitions as the single source of truth.
package cliconfig

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
)

const Prefix = "GO_DESKTOP_"

// PasswordEnv is the one password environment variable for all protocols.
const PasswordEnv = Prefix + "PASSWORD"

func envName(name string) string {
	return Prefix + strings.ToUpper(strings.ReplaceAll(name, "-", "_"))
}

// ReadFile reads one explicitly selected, bounded JSON object. Duplicate
// keys, nested values, trailing data and null are rejected. No contents or
// file paths are included in errors; the file may contain credentials.
func ReadFile(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, errors.New("cannot open config file")
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() > 1<<20 {
		return nil, errors.New("config must be a regular file no larger than 1 MiB")
	}
	d := json.NewDecoder(io.LimitReader(f, 1<<20+1))
	d.UseNumber()
	open, err := d.Token()
	if err != nil || open != json.Delim('{') {
		return nil, errors.New("config must be a JSON object")
	}
	result := make(map[string]string)
	for d.More() {
		k, e := d.Token()
		key, ok := k.(string)
		if e != nil || !ok {
			return nil, errors.New("invalid config key")
		}
		if _, exists := result[key]; exists {
			return nil, errors.New("duplicate config key")
		}
		v, err := d.Token()
		if err != nil {
			return nil, errors.New("invalid config value")
		}
		switch v := v.(type) {
		case string:
			result[key] = v
		case bool:
			result[key] = fmt.Sprint(v)
		case json.Number:
			result[key] = string(v)
		default:
			return nil, errors.New("config option values must be strings, numbers or booleans")
		}
	}
	if token, e := d.Token(); e != nil || token != json.Delim('}') {
		return nil, errors.New("invalid config object")
	}
	if _, e := d.Token(); e != io.EOF {
		return nil, errors.New("unexpected data after config object")
	}
	return result, nil
}

// RoutingOption selects a flag needed before the protocol-specific FlagSet
// exists. Child argv after -- is never examined. All remaining options are
// validated by the selected handler.
func RoutingOption(args []string, name string) (string, bool, error) {
	var value string
	var found bool
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" || !strings.HasPrefix(arg, "-") {
			break
		}
		key, v, eq := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(arg, "-"), "-"), "=")
		if key == name {
			if found {
				return "", false, fmt.Errorf("%s must be selected once", name)
			}
			if !eq {
				i++
				if i >= len(args) {
					return "", false, fmt.Errorf("missing %s value", name)
				}
				v = args[i]
			}
			if v == "" {
				return "", false, fmt.Errorf("missing %s value", name)
			}
			found, value = true, v
			continue
		}
		// Password and password-file are always strings, including values
		// beginning with dashes which must never be interpreted as switches.
		if !eq && (key == "password" || key == "password-file" || key == "config" || key == "protocol") && i+1 < len(args) {
			i++
		} else if !eq && i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
			i++
		}
	}
	return value, found, nil
}

func ConfigPath(args []string) (string, bool, error) {
	if v, ok, err := RoutingOption(args, "config"); ok || err != nil {
		return v, ok, err
	}
	if v, ok := os.LookupEnv(Prefix + "CONFIG"); ok && v != "" {
		return v, true, nil
	}
	return "", false, nil
}

// Protocol determines dispatch from CLI > ENV > JSON. It is checked again
// by Parse and the selected command's semantic validation.
func Protocol(args []string) (string, error) {
	if v, ok, e := RoutingOption(args, "protocol"); ok || e != nil {
		return v, e
	}
	if v, ok := os.LookupEnv(Prefix + "PROTOCOL"); ok {
		return v, nil
	}
	if path, ok, e := ConfigPath(args); e != nil {
		return "", e
	} else if ok {
		values, e := ReadFile(path)
		if e != nil {
			return "", e
		}
		return values["protocol"], nil
	}
	return "", nil
}

// Parse resolves registered flags, preserving the FlagSet's
// normal args/help behavior and Visit visibility. Password and password-file
// are one logical setting: a higher layer replaces either lower spelling,
// while competing sources at the same level are rejected.
func Parse(fs *flag.FlagSet, args []string) error {
	config := fs.String("config", "", "path to JSON options (or GO_DESKTOP_CONFIG); precedence: flags > env > file")
	// Suppress parser diagnostics that could contain a value. Usage itself
	// contains defaults and descriptions only, and remains available.
	output := fs.Output()
	fs.SetOutput(io.Discard)
	err := fs.Parse(args)
	fs.SetOutput(output)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fs.Usage()
			return err
		}
		// Preserve the familiar error classification without echoing its payload.
		if strings.HasPrefix(err.Error(), "flag provided but not defined") {
			err = errors.New("flag provided but not defined (see -h)")
		} else {
			err = errors.New("invalid or missing flag value (see -h)")
		}
		fmt.Fprintln(output, err)
		return err
	}
	if fs.NArg() != 0 && fs.Name() != "capture-stdio" {
		return errors.New("unexpected positional arguments (see -h)")
	}
	cli := make(map[string]string)
	fs.Visit(func(f *flag.Flag) {
		if f.Name != "config" {
			cli[f.Name] = f.Value.String()
		}
	})
	path, explicit, e := ConfigPath(args)
	if e != nil {
		return e
	}
	if *config != "" {
		path, explicit = *config, true
	}
	file := make(map[string]string)
	if explicit {
		data, e := ReadFile(path)
		if e != nil {
			return e
		}
		for k, v := range data {
			if k == "config" || fs.Lookup(k) == nil {
				return errors.New("unknown or unsupported option in config file (see -h)")
			}
			file[k] = v
		}
	}
	env := make(map[string]string)
	fs.VisitAll(func(f *flag.Flag) {
		if f.Name != "config" {
			if v, ok := os.LookupEnv(envName(f.Name)); ok {
				env[f.Name] = v
			}
		}
	})
	effective := make(map[string]string)
	for _, layer := range []map[string]string{file, env, cli} {
		if _, p := layer["password"]; p {
			if _, f := layer["password-file"]; f {
				return errors.New("choose password or password-file at the same configuration level, not both")
			}
			delete(effective, "password-file")
		} else if _, f := layer["password-file"]; f {
			delete(effective, "password")
		}
		for k, v := range layer {
			effective[k] = v
		}
	}
	// Clear parsed defaults for the losing credential member. This avoids
	// accidentally using a lower-precedence password/file from another source.
	for _, k := range []string{"password", "password-file"} {
		if f := fs.Lookup(k); f != nil {
			if _, ok := effective[k]; !ok {
				_ = f.Value.Set(f.DefValue)
			}
		}
	}
	// Validate selected values. Errors identify the flag, never its value.
	for k, v := range effective {
		if (k == "password" || k == "password-file" || k == "protocol") && v == "" {
			return fmt.Errorf("%s cannot be empty", k)
		}
		if k == "protocol" && v == "vnc" {
			v = "rfb"
		}
		if e := fs.Set(k, v); e != nil {
			return fmt.Errorf("invalid value for %s", k)
		}
	}
	return nil
}
