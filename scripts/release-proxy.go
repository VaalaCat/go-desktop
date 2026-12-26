//go:build ignore

// A local, unpublished Go module proxy for testing installation from an
// unrelated consumer without go.work or replace directives. Never publishes.
package main

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"
	modzip "golang.org/x/mod/zip"
)

func must(err error) {
	if err != nil {
		panic(err)
	}
}

func main() {
	if len(os.Args) != 4 {
		panic("usage: release-proxy ROOT PROXY VERSION")
	}
	root, proxy, version := os.Args[1], os.Args[2], os.Args[3]
	count := 0
	must(filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, e := filepath.Rel(root, path)
		if e != nil {
			return e
		}
		if d.IsDir() && rel != "." && (strings.HasPrefix(rel, "examples") || d.Name() == ".git" || d.Name() == "dist" || d.Name() == "node_modules" || d.Name() == "target" || d.Name() == "release") {
			return filepath.SkipDir
		}
		if d.Name() != "go.mod" || d.IsDir() {
			return nil
		}
		raw, e := os.ReadFile(path)
		if e != nil {
			return e
		}
		f, e := modfile.Parse(path, raw, nil)
		if e != nil {
			return e
		}
		if len(f.Replace) != 0 {
			return fmt.Errorf("%s has replace directives", rel)
		}
		if f.Module == nil {
			return fmt.Errorf("missing module %s", rel)
		}
		mp := f.Module.Mod.Path
		if !strings.HasPrefix(mp, "github.com/VaalaCat/go-desktop") {
			return fmt.Errorf("unexpected module %s", mp)
		}
		ev, e := module.EscapeVersion(version)
		if e != nil {
			return e
		}
		ep, e := module.EscapePath(mp)
		if e != nil {
			return e
		}
		dest := filepath.Join(proxy, ep, "@v")
		if e = os.MkdirAll(dest, 0755); e != nil {
			return e
		}
		if e = os.WriteFile(filepath.Join(dest, "list"), []byte(version+"\n"), 0644); e != nil {
			return e
		}
		meta, e := json.Marshal(map[string]string{"Version": version, "Time": "2026-12-23T00:00:00Z"})
		if e != nil {
			return e
		}
		if e = os.WriteFile(filepath.Join(dest, ev+".info"), meta, 0644); e != nil {
			return e
		}
		if e = os.WriteFile(filepath.Join(dest, ev+".mod"), raw, 0644); e != nil {
			return e
		}
		zp := filepath.Join(dest, ev+".zip")
		out, e := os.Create(zp)
		if e != nil {
			return e
		}
		v := module.Version{Path: mp, Version: version}
		e = modzip.CreateFromDir(out, v, filepath.Dir(path))
		closeErr := out.Close()
		if e != nil {
			return e
		}
		if closeErr != nil {
			return closeErr
		}
		if _, e = modzip.CheckZip(v, zp); e != nil {
			return e
		}
		count++
		fmt.Printf("staged %s@%s\n", mp, version)
		return nil
	}))
	if count == 0 {
		panic("no modules staged")
	}
	fmt.Printf("staged %d unpublished modules\n", count)
}
