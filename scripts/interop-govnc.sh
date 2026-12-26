#!/bin/sh
# Independent server interoperability check; no third-party server dependency
# is added to the actual SDK go.mod. Uses only an in-memory connection.
set -eu
root="$(cd "$(dirname "$0")/.." && pwd)"
d="$(mktemp -d)"
trap 'rm -rf "$d"' EXIT
cd "$d"
cat >go.mod <<MOD
module go-desktop-interop

go 1.26

require (
 github.com/VaalaCat/go-desktop v0.0.0
 github.com/anchorbrowser/govnc v0.1.0
)
replace github.com/VaalaCat/go-desktop => "$root"
MOD
cat >main.go <<'GO'
package main
import (
 "context"
 "fmt"
 "image"
 "image/color"
 "log"
 "net"
 "time"
 "github.com/anchorbrowser/govnc"
 other "github.com/anchorbrowser/govnc/rfb"
 "github.com/VaalaCat/go-desktop/protocol/rfb"
 "github.com/VaalaCat/go-desktop/desktop"
)
func main(){
 ctx,cancel:=context.WithTimeout(context.Background(),5*time.Second);defer cancel()
 keys:=make(chan other.KeyEvent,2)
 s,e:=govnc.NewServer(govnc.Options{Name:"independent GoVNC fixture",OnSession:func(_ *govnc.Session)govnc.Hooks{return govnc.Hooks{Key:[]govnc.KeyHandler{func(_ context.Context,v other.KeyEvent)bool{keys<-v;return true}}}}});if e!=nil{log.Fatal(e)}
 img:=image.NewRGBA(image.Rect(0,0,17,13))
 for y:=0;y<13;y++{for x:=0;x<17;x++{img.SetRGBA(x,y,color.RGBA{uint8(x),uint8(y*4),uint8(x+y),255})}}
 s.Publish(govnc.Frame{Image:img})
 a,z:=net.Pipe();defer a.Close()
 go func(){_ = s.ServeConn(ctx,a)}()
 c,e:=rfb.Connect(ctx,z,rfb.ClientConfig{AllowNone:true});if e!=nil{log.Fatal(e)};defer c.Close()
 if e=c.Request(img.Bounds(),false);e!=nil{log.Fatal(e)}
 u,e:=c.ReadUpdate();if e!=nil{log.Fatal(e)}
 if u.Buffer.Bounds()!=img.Bounds(){log.Fatal("size mismatch")}
 for y:=0;y<13;y++{for x:=0;x<17;x++{p:=u.Buffer.Row(y,x,1);want:=img.RGBAAt(x,y);if p[0]!=want.B||p[1]!=want.G||p[2]!=want.R||p[3]!=255{log.Fatal("pixel mismatch",x,y,p,want)}}}
 if e=c.SendInput(desktop.Event{Kind:desktop.Key,Keysym:'a',Down:true});e!=nil{log.Fatal(e)}
 if e=c.SendInput(desktop.Event{Kind:desktop.Key,Keysym:'a',Down:false});e!=nil{log.Fatal(e)}
 for i:=0;i<2;i++{select{case v:=<-keys:if v.Keysym!='a'||v.Down!=(i==0){log.Fatal("key mismatch",v)};case <-ctx.Done():log.Fatal("input timeout")}}
 fmt.Println("PASS: go-desktop RFB client -> independent GoVNC v0.1.0 server; all 221 pixels and 2 key events verified")
}
GO
CGO_ENABLED=0 go run -mod=mod -buildvcs=false .
