#!/usr/bin/env python3
"""Pack identical SDK source and prebuilt per-platform tools; no publishing."""
import argparse
import hashlib
import os
import pathlib
import re
import shutil
import subprocess
import tarfile
import tempfile
import zipfile

ROOT = pathlib.Path(__file__).resolve().parents[1]
LIMIT = 20 * 1024 * 1024
PLATFORMS = {"macOS": "darwin", "Windows": "windows", "Linux": "linux", "WASM": "wasm"}
COMMON = """go-desktop SDK · v0.1.0 · MIT (original code)

项目源码、当前文档和平台测试工具同源；第三方许可证和声明完整保留。

一键自测仅本机运行、不会自动联网、安装驱动或上传报告。请勿在有私人内容的屏幕上测试，也不要公开暴露未经认证的 RFB None 或 Native Session。

依据运行时硬件能力选择编码路径；交叉构建不等于真实硬件验收。项目入门见 source/README.md，文档入口见 source/docs/README.md，平台限制见 source/docs/capabilities.md。

基准运行方法见 source/benchmarks/README.md。测试日志和截图由本机运行生成，不随包分发。
"""
SHELL = """#!/bin/sh
set -eu
cd "$(dirname "$0")"
case "$(uname -m)" in arm64|aarch64) arch=arm64;; x86_64|amd64) arch=amd64;; *) echo "Unsupported architecture"; exit 1;; esac
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT HUP INT TERM
exe="./bin/$arch/go-desktop"
"$exe" capture-stdio -protocol session -out "$tmp/session.png" -- "$exe" serve-stdio -protocol session -width 640 -height 360 -fps 0
echo "Native Session synthetic stdio: PASS (no desktop capture)"
rm -rf "$tmp"
trap - EXIT HUP INT TERM
exec "./bin/$arch/go-desktop-check" --auto "$@"
"""
PS = r'''$ErrorActionPreference = "Stop"
Set-Location $PSScriptRoot
$hostArch = try { [System.Runtime.InteropServices.RuntimeInformation]::OSArchitecture.ToString() } catch { if ($env:PROCESSOR_ARCHITEW6432) { $env:PROCESSOR_ARCHITEW6432 } else { $env:PROCESSOR_ARCHITECTURE } }
if ($hostArch -eq "Arm64") { $arch = "arm64" } elseif ($hostArch -eq "X64" -or $hostArch -eq "AMD64") { $arch = "amd64" } else { throw "Unsupported architecture: $hostArch" }
$exe = Join-Path $PSScriptRoot "bin\$arch\go-desktop.exe"
$tmp = Join-Path ([System.IO.Path]::GetTempPath()) ("go-desktop-" + [Guid]::NewGuid().ToString() + ".png")
try {
    & $exe capture-stdio -protocol session -out $tmp -- $exe serve-stdio -protocol session -width 640 -height 360 -fps 0
    if ($LASTEXITCODE -ne 0) { throw "Native Session synthetic stdio failed" }
    Write-Host "Native Session synthetic stdio: PASS (no desktop capture)"
} finally { if (Test-Path -LiteralPath $tmp) { Remove-Item -LiteralPath $tmp } }
& ".\bin\$arch\go-desktop-check.exe" --auto @args
exit $LASTEXITCODE
'''
INSTRUCTIONS = {
    "macOS": "\n解压后：bash run-test.command。Apple Silicon / Intel 自动选择。未公证；若系统阻止运行，使用 source/ 本地构建，不绕过系统保护。\n",
    "Windows": "\n解压后：在 PowerShell 运行 .\\run-test.ps1。AMD64/ARM64 自动选择。本轮只查 GPU 可运行 .\\run-test.ps1 --gpu-only（无桌面采集、无需选择显示器或授权键鼠）。GPU 路径需系统 Media Foundation 和兼容硬件；N 版或缺少硬件明确报错。虚拟屏使用已安装并启用的签名 IddCx 驱动（如 VirtualDrivers/Virtual-Display-Driver），先按 Windows 显示设置扩展，随后在一键工具选择该活动屏；本包不安装驱动。\n",
    "Linux": "\n解压后：bash run-test.sh。AMD64/ARM64 自动选择。Wayland 只有一个可选 render node 时一键自动试原生 GPU；多个设备/非 wlroots compositor 明确报告不可用。默认 VA 编解码直接系统 libva/DRM 驱动，不加载 GStreamer，不执行任何安装。\n",
    "WASM": "\nbin/ 中包含 WASI、JS/WASM 与 WebCodecs surface demo。source/examples/wasi、source/web/README.md 提供 direct Session roundtrip 的运行说明，source/bindings/rust 为 Rust Wasmtime host；接口说明从 source/docs/README.md 查阅。\n"
}

def digest(data):
    return hashlib.sha256(data).hexdigest()

def collect_source(dst):
    tracked = subprocess.check_output(["git", "ls-files", "-z"], cwd=ROOT)
    for name in tracked.split(b"\0"):
        if not name:
            continue
        rel = pathlib.Path(os.fsdecode(name))
        p = ROOT / rel
        if not p.is_file() or p.is_symlink():
            continue
        q=dst/rel
        q.parent.mkdir(parents=True,exist_ok=True)
        shutil.copyfile(p,q)
        q.chmod(0o755 if p.suffix in {".sh",".command"} else 0o644)

def manifest(directory):
    return {p.relative_to(directory).as_posix():digest(p.read_bytes())
            for p in sorted(directory.rglob("*")) if p.is_file() and p.name!="SHA256SUMS"}

def pack_zip(directory,out):
    with zipfile.ZipFile(out,"w",zipfile.ZIP_DEFLATED,compresslevel=9) as z:
        for f in sorted(directory.rglob("*")):
            if f.is_file():z.write(f, f"{directory.name}/{f.relative_to(directory).as_posix()}")
    with zipfile.ZipFile(out) as z:
        assert z.testzip() is None
        m=manifest(directory)
        for f,sha in m.items(): assert digest(z.read(f"{directory.name}/{f}"))==sha
        assert z.read(f"{directory.name}/SHA256SUMS")== (directory/"SHA256SUMS").read_bytes()

def pack_xz(directory,out):
    # Linux tools already understand tar.xz; this keeps a single archive
    # within the desktop attachment size even with both architectures.
    with out.open("wb") as f:
        tar=subprocess.Popen(["tar","-C",str(directory.parent),"-cf","-",directory.name],stdout=subprocess.PIPE)
        xz=subprocess.run(["xz","-T2","-6","-c"],stdin=tar.stdout,stdout=f,check=True)
        tar.stdout.close()
        assert tar.wait()==0
    m=manifest(directory)
    with tarfile.open(out,"r:xz") as t:
        for item in t:
            if not item.isfile():continue
            rel=item.name.split("/",1)[1]
            b=t.extractfile(item).read()
            if rel=="SHA256SUMS": assert b==(directory/rel).read_bytes()
            else: assert digest(b)==m.pop(rel)
        assert not m

def main():
    ap=argparse.ArgumentParser()
    ap.add_argument("built",type=pathlib.Path)
    ap.add_argument("out",type=pathlib.Path)
    ap.add_argument("--platform",action="append",choices=PLATFORMS,help="optional subset; use immutable identical source for split runs")
    ap.add_argument("--label",default="",help="optional build label for the package name, not a module version")
    args=ap.parse_args()
    if args.label and not re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9._-]{0,31}",args.label):
        ap.error("invalid package label")
    suffix=f"-{args.label}" if args.label else ""
    built=args.built.resolve()
    out=args.out.resolve()
    out.mkdir(parents=True,exist_ok=True)
    sources=None
    with tempfile.TemporaryDirectory(prefix="go-desktop-devkit-") as tmp:
        base=pathlib.Path(tmp)
        shared=base/"shared-source"
        collect_source(shared)
        sources=manifest(shared)
        for label,osname in PLATFORMS.items():
            if args.platform and label not in args.platform: continue
            dirname=f"go-desktop-{label}-{(ROOT / 'VERSION').read_text().strip()}{suffix}"
            d=base/dirname
            shutil.copytree(shared,d/"source")
            assert manifest(d/"source")==sources
            shutil.copytree(built/osname,d/"bin")
            (d/"README-先读.txt").write_text(COMMON+INSTRUCTIONS[label],encoding="utf-8")
            if label in {"macOS","Linux"}:
                p=d/("run-test.command" if label=="macOS" else "run-test.sh")
                p.write_text(SHELL,encoding="utf-8");p.chmod(0o755)
            elif label=="Windows":
                (d/"run-test.ps1").write_text(PS,encoding="utf-8-sig")
            m=manifest(d)
            (d/"SHA256SUMS").write_text("".join(f"{sha}  {name}\n" for name,sha in m.items()),encoding="utf-8")
            if label in {"macOS","Linux"}:
                z=out/f"{dirname}-DevKit.tar.xz"
                pack_xz(d,z)
            else:
                z=out/f"{dirname}-DevKit.zip"
                pack_zip(d,z)
                if z.stat().st_size>LIMIT:
                    z.unlink()
                    z=out/f"{dirname}-DevKit.tar.xz"
                    pack_xz(d,z)
            assert z.stat().st_size<=LIMIT, f"{label} package too large"
            print(z.name,z.stat().st_size,digest(z.read_bytes()),flush=True)

if __name__=="__main__":
    main()
