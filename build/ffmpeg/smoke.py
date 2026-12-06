#!/usr/bin/env python3
"""Release-only native startup and local FFmpeg conversion acceptance gate."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import shutil
import signal
import subprocess
import tempfile
import time


def terminate_process_tree(process, goos):
    if process.poll() is not None:
        return
    if goos == "windows" or os.name == "nt":
        subprocess.run(
            ["taskkill", "/T", "/F", "/PID", str(process.pid)],
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
            check=False,
            timeout=15,
        )
        if process.poll() is None:
            process.terminate()
        try:
            process.wait(timeout=10)
        except subprocess.TimeoutExpired:
            process.kill()
            process.wait(timeout=10)
        return
    try:
        os.killpg(process.pid, signal.SIGTERM)
    except ProcessLookupError:
        return
    try:
        process.wait(timeout=10)
    except subprocess.TimeoutExpired:
        try:
            os.killpg(process.pid, signal.SIGKILL)
        except ProcessLookupError:
            pass
        process.wait(timeout=10)


def cleanup_temp_dir(path):
    for attempt in range(10):
        try:
            shutil.rmtree(path)
            return
        except FileNotFoundError:
            return
        except PermissionError:
            if attempt == 9:
                shutil.rmtree(path, ignore_errors=True)
                return
            time.sleep(0.5)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--target", required=True)
    parser.add_argument("--stage", type=Path, required=True)
    parser.add_argument("--report", type=Path, required=True)
    args = parser.parse_args()
    goos, _ = args.target.split("-")
    stage = args.stage.resolve()
    root = stage / "ConvertGo.app/Contents/MacOS" if goos == "darwin" else stage
    suffix = ".exe" if goos == "windows" else ""
    ffmpeg = root / "resources/ffmpeg" / args.target / ("ffmpeg" + suffix)
    ffprobe = ffmpeg.with_name("ffprobe" + suffix)
    metadata_dir = (stage / "ConvertGo.app/Contents/Resources/ffmpeg" / args.target) if goos == "darwin" else ffmpeg.parent
    info = json.loads((metadata_dir / "build-info.json").read_text())
    if info["target"] != args.target:
        raise RuntimeError("FFmpeg target metadata mismatch")
    for filename, expected in info["binaries"].items():
        with ffmpeg.with_name(filename).open("rb") as binary:
            actual = hashlib.file_digest(binary, "sha256").hexdigest()
        if actual != expected["sha256"]:
            raise RuntimeError("FFmpeg sidecar hash mismatch: " + filename)

    def capture(command):
        try:
            return subprocess.check_output([str(arg) for arg in command], stderr=subprocess.STDOUT, text=True, timeout=90)
        except subprocess.CalledProcessError as exc:
            detail = (exc.output or "").strip()
            raise RuntimeError(f"command {command} exited with status {exc.returncode}: {detail}") from exc

    encoders = capture([ffmpeg, "-hide_banner", "-encoders"])
    for encoder in ("libx264", "libx265", "libvpx-vp9", "libopus", "libmp3lame"):
        if encoder not in encoders:
            raise RuntimeError("required encoder missing: " + encoder)
    protocols = capture([ffmpeg, "-hide_banner", "-protocols"]).splitlines()
    if any(line.strip() in ("http", "https", "tcp", "udp", "rtmp", "rtsp", "tls") for line in protocols):
        raise RuntimeError("network protocol present in local-only FFmpeg build")

    temporary = Path(tempfile.mkdtemp(prefix="convertgo-release-smoke-"))
    try:
        output = temporary / "converted.mp4"
        capture([ffmpeg, "-hide_banner", "-loglevel", "error", "-f", "lavfi", "-i", "testsrc2=size=320x180:rate=24:duration=2",
                 "-f", "lavfi", "-i", "sine=frequency=1000:duration=2", "-vf", "scale=160:90", "-c:v", "libx264", "-c:a", "aac", "-shortest", output])
        probe = json.loads(capture([ffprobe, "-v", "error", "-show_entries", "stream=codec_type,codec_name,width,height:format=duration", "-of", "json", output]))
        if not any(stream.get("codec_name") == "h264" and stream.get("width") == 160 and stream.get("height") == 90 for stream in probe["streams"]):
            raise RuntimeError("H.264 conversion smoke check failed")
        if not any(stream.get("codec_name") == "aac" for stream in probe["streams"]):
            raise RuntimeError("AAC conversion smoke check failed")
        if not 1.8 < float(probe["format"]["duration"]) < 2.3:
            raise RuntimeError("unexpected converted media duration")

        application = root / ("ConvertGo" + suffix)
        temp_config = temporary / "config"
        temp_config.mkdir(parents=True, exist_ok=True)
        env = os.environ.copy()
        env.update({
            "XDG_CONFIG_HOME": str(temp_config),
            "APPDATA": str(temp_config),
            "LOCALAPPDATA": str(temp_config),
        })
        if goos == "darwin":
            temp_home = temporary / "home"
            temp_home.mkdir(parents=True, exist_ok=True)
            env["HOME"] = str(temp_home)

        log = temporary / "application.log"
        popen_kwargs = {"cwd": root, "env": env}
        if goos != "windows" and os.name != "nt":
            popen_kwargs["start_new_session"] = True
        with log.open("wb") as stream:
            process = subprocess.Popen([str(application)], stdout=stream, stderr=stream, **popen_kwargs)
            try:
                deadline = time.monotonic() + 8.0
                while time.monotonic() < deadline:
                    if process.poll() is not None:
                        stream.flush()
                        app_output = log.read_text(errors="replace").strip()
                        raise RuntimeError(
                            f"application exited during startup (code {process.returncode}): {app_output}"
                        )
                    time.sleep(0.5)
            finally:
                terminate_process_tree(process, goos)
        app_log = log.read_text(errors="replace")
        if "panic:" in app_log or "fatal error:" in app_log:
            raise RuntimeError("application logged a fatal error during startup: " + app_log.strip())
    finally:
        cleanup_temp_dir(temporary)

    args.report.parent.mkdir(parents=True, exist_ok=True)
    args.report.write_text(json.dumps({"target": args.target, "application_started": True, "ffprobe_local_probe": True,
                                      "h264_aac_conversion": True, "sidecar_hashes": True,
                                      "note": "Startup/process and local-media gate only; not full interactive UI or physical GPU validation."}, indent=2) + "\n")


if __name__ == "__main__":
    main()
