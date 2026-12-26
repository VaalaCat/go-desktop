"""Regenerate v5.2 video fixture using the actual upstream Streamer.java.
Needs JDK 21 and a local official v5.2 Streamer.java; no Android device.
Usage: python3 testdata/generate_fixture.py /path/to/Streamer.java
The IO, MediaCodec, Codec and AudioCodec stubs only provide host dependencies.
Synthetic inputs come from testdata/source.h264, source.h265 and source.av1.
"""
import hashlib
import pathlib
import shutil
import subprocess
import sys
import tempfile

here = pathlib.Path(__file__).resolve().parent
src = pathlib.Path(sys.argv[1]).read_bytes()
if hashlib.sha256(src).hexdigest() != "6e0183bd0373b2f85867a3196cdc3829696782d3cf1f807f131f923b9dff8eff":
    raise SystemExit("not the verified v5.2 Streamer.java")

with tempfile.TemporaryDirectory() as tmp:
    p = pathlib.Path(tmp)
    files = {
        "com/genymobile/scrcpy/device/Streamer.java": src.decode(),
        "android/media/MediaCodec.java": """
package android.media;
public class MediaCodec {
    public static final int BUFFER_FLAG_CODEC_CONFIG=2, BUFFER_FLAG_KEY_FRAME=1;
    public static class BufferInfo { public long presentationTimeUs; public int flags; }
}
""",
        "com/genymobile/scrcpy/model/Codec.java": """
package com.genymobile.scrcpy.model;
public interface Codec { int getId(); }
""",
        "com/genymobile/scrcpy/audio/AudioCodec.java": """
package com.genymobile.scrcpy.audio;
public enum AudioCodec implements com.genymobile.scrcpy.model.Codec {
    OPUS, FLAC;
    public int getId(){return 0;}
}
""",
        "com/genymobile/scrcpy/util/IO.java": """
package com.genymobile.scrcpy.util;
import java.io.*;
import java.nio.*;
public class IO {
    public static final ByteArrayOutputStream output=new ByteArrayOutputStream();
    public static void writeFully(FileDescriptor fd, ByteBuffer b) {
        while (b.hasRemaining()) output.write(b.get());
    }
    public static void writeFully(FileDescriptor fd, byte[] b, int off, int len) {
        output.write(b,off,len);
    }
}
""",
        "GenerateMulti.java": """
import java.nio.*;
import java.nio.file.*;
import java.io.*;
import java.util.*;
import com.genymobile.scrcpy.device.Streamer;
import com.genymobile.scrcpy.util.IO;
public class GenerateMulti {
    public static void main(String[] args) throws Exception {
        byte[] data=Files.readAllBytes(Path.of(args[0]));
        boolean h265=args[2].equals("h265");
        if (data.length!=(h265?6352:1781)) throw new AssertionError("wrong source fixture");
        // Video-first forward socket, with same explicit device metadata
        // prefix as DesktopConnection. Actual streamer writes media frames.
        IO.output.write(0);
        IO.output.write(Arrays.copyOf("fixture-device".getBytes(java.nio.charset.StandardCharsets.UTF_8),64));
        Streamer s=new Streamer(FileDescriptor.out,()->h265?0x68323635:0x00617631,true,true);
        int split=h265?4619:988;
        int configStart=h265?0:2, configEnd=h265?84:14;
        // AV1 sequence header is a standalone codec-config OBU; do not
        // fabricate a video frame out of it. Temporal delimiters need not
        // appear inside MediaCodec packet boundaries.
        s.writeVideoHeader();
        s.writeSessionMeta(160,96,false);
        s.writePacket(ByteBuffer.wrap(data,configStart,configEnd-configStart),0,true,false);
        s.writePacket(ByteBuffer.wrap(data,configEnd,split-configEnd),1000,false,true);
        s.writePacket(ByteBuffer.wrap(data,split,data.length-split),501000,false,false);
        // Same-size encoder generation restart with fresh configuration.
        s.writeSessionMeta(160,96,true);
        s.writePacket(ByteBuffer.wrap(data,configStart,configEnd-configStart),0,true,false);
        s.writePacket(ByteBuffer.wrap(data,configEnd,split-configEnd),1001000,false,true);
        Files.write(Path.of(args[1]),IO.output.toByteArray());
    }
}
""",
        "Generate.java": """
import java.nio.*;
import java.nio.file.*;
import java.io.*;
import java.util.*;
import com.genymobile.scrcpy.device.Streamer;
import com.genymobile.scrcpy.util.IO;
public class Generate {
    public static void main(String[] args) throws Exception {
        byte[] data=Files.readAllBytes(Path.of(args[0]));
        if(data.length!=1587) throw new AssertionError();
        byte[] name=Arrays.copyOf("fixture-device".getBytes(java.nio.charset.StandardCharsets.UTF_8),64);
        // Verified DesktopConnection framing: forward dummy and padded name.
        IO.output.write(0);
        IO.output.write(name);
        Streamer s=new Streamer(FileDescriptor.out,()->0x68323634,true,true);
        s.writeVideoHeader();
        s.writeSessionMeta(320,180,false);
        s.writePacket(ByteBuffer.wrap(data,6,34),0,true,false);
        byte[] idr=new byte[6+1322-40];
        System.arraycopy(data,0,idr,0,6);
        System.arraycopy(data,40,idr,6,1322-40);
        s.writePacket(ByteBuffer.wrap(idr),1_000_000,false,true);
        s.writePacket(ByteBuffer.wrap(data,1322,data.length-1322),1_100_000,false,false);
        // New same-size session, flagged client resize, encoder config repeated.
        s.writeSessionMeta(320,180,true);
        s.writePacket(ByteBuffer.wrap(data,6,34),0,true,false);
        s.writePacket(ByteBuffer.wrap(idr),1_200_000,false,true);
        Files.write(Path.of(args[1]),IO.output.toByteArray());
    }
}
""",
    }
    for path, content in files.items():
        f = p / path
        f.parent.mkdir(parents=True, exist_ok=True)
        f.write_text(content)
    # The installed Java runtime may not ship the javac launcher.
    javac = [shutil.which("javac")] if shutil.which("javac") else ["java", "-m", "jdk.compiler/com.sun.tools.javac.Main"]
    subprocess.run(javac + list(files), cwd=p, check=True)
    subprocess.run(["java","-cp",str(p),"Generate",str(here/"source.h264"),str(here/"stream-v5.2.bin")],check=True)

    for codec in ("h265", "av1"):
        subprocess.run(["java", "-cp", str(p), "GenerateMulti", str(here/("source."+codec)), str(here/("stream-v5.2-"+codec+".bin")), codec], check=True)
