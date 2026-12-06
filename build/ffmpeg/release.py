#!/usr/bin/env python3
"""Build and package the application with its matching FFmpeg source bundle."""
import argparse
from contextlib import contextmanager
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import tarfile

from build import HERE, ROOT, TARGETS, digest


RUNTIME = """ConvertGo runtime requirements

Windows: Windows 10 or newer, with Microsoft Edge WebView2 Runtime installed.
The application never downloads WebView2 automatically. Install the runtime
from Microsoft's official distribution before starting ConvertGo.
macOS: macOS 12 or newer. Packages are not Developer ID signed or notarized;
Gatekeeper may require an explicit user override. Ad-hoc signatures only
preserve executable integrity and are not an Apple identity assertion.
Linux amd64/arm64: Ubuntu 24.04-compatible userspace (glibc 2.39 or newer).
Linux 386: Debian 12-compatible userspace (glibc 2.36 or newer).
All Linux targets need a graphical session, GTK 3, WebKitGTK 4.1 (libsoup 3),
libstdc++6, Fontconfig and system fonts. Debian/Ubuntu example:
  sudo apt install libgtk-3-0 libwebkit2gtk-4.1-0 libstdc++6 fontconfig fonts-dejavu-core
On distributions using the t64 transition, the GTK package may be libgtk-3-0t64.
Use the distribution's package manager; no dependencies are downloaded at app startup.
FFmpeg has network protocols disabled. GPU encoders still require a compatible
local GPU and vendor driver; a compiled backend is not proof of GPU availability.
"""

UNINST_KEY = r"Software\Microsoft\Windows\CurrentVersion\Uninstall\ConvertGo"


def run(command, env=None):
    subprocess.run([str(arg) for arg in command], cwd=ROOT, env=env, check=True)


def validate_version(version):
    if not re.fullmatch(r"v[0-9]+\.[0-9]+\.[0-9]+(?:-[0-9A-Za-z.-]+)?", version):
        raise ValueError("release version must be a v-prefixed semantic version")


def numeric_version(version):
    match = re.fullmatch(r"v([0-9]+\.[0-9]+\.[0-9]+)(?:-[0-9A-Za-z.-]+)?", version)
    if not match:
        raise ValueError("release version must be a v-prefixed semantic version")
    return match.group(1)


def nsis_escape(value):
    text = str(value)
    if "\n" in text or "\r" in text:
        raise ValueError("NSIS string value must not contain line breaks")
    return text.replace("$", "$$").replace('"', '$\\"')


def nsis_compile_path(value):
    text = str(value)
    if any(ch in text for ch in ("\n", "\r", '"')) or "${" in text or "$%" in text:
        raise ValueError("unsupported character sequence in NSIS compile-time path: " + text)
    return text


def load_wails_info():
    config = json.loads((ROOT / "wails.json").read_text())
    info = config.get("info") or {}
    return {
        "companyName": info.get("companyName") or "LaokeQwQ",
        "productName": info.get("productName") or "ConvertGo",
        "copyright": info.get("copyright") or "Copyright (c) LaokeQwQ",
        "comments": info.get("comments") or "Local desktop media transcoder powered by Go, Wails, and FFmpeg",
    }


@contextmanager
def stamped_wails_config(version):
    path = ROOT / "wails.json"
    original = path.read_bytes()
    config = json.loads(original.decode("utf-8"))
    info = dict(config.get("info") or {})
    info["productVersion"] = numeric_version(version)
    config["info"] = info
    path.write_text(json.dumps(config, ensure_ascii=False, indent=2) + "\n")
    try:
        yield
    finally:
        path.write_bytes(original)


def build_app(target, version, repository):
    validate_version(version)
    if not re.fullmatch(r"[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+", repository):
        raise ValueError("invalid release repository")
    goos, goarch = target.split("-")
    env = os.environ.copy()
    env.update({"GOOS": goos, "GOARCH": goarch, "CGO_ENABLED": "0" if goos == "windows" else "1"})
    if goos == "darwin":
        env["MACOSX_DEPLOYMENT_TARGET"] = "12.0"
        # Wails v2 unconditionally appends -mmacosx-version-min=10.13 unless already present.
        for flag_var in ("CGO_CFLAGS", "CGO_LDFLAGS"):
            existing = env.get(flag_var, "").strip()
            if "-mmacosx-version-min=" not in existing:
                env[flag_var] = (existing + " -mmacosx-version-min=12.0").strip()
    filename = "ConvertGo.exe" if goos == "windows" else "ConvertGo"
    target_flag = "linux" if target == "linux-386" else goos + "/" + goarch
    command = ["wails", "build", "-clean", "-s", "-skipbindings", "-nosyncgomod", "-m", "-trimpath", "-platform", target_flag,
               "-o", filename, "-ldflags", "-s -w -X main.version=" + version + " -X main.githubRepository=" + repository]
    if goos == "linux":
        command += ["-tags", "webkit2_41"]
    if goos == "windows":
        command += ["-webview2", "error"]
    with stamped_wails_config(version):
        run(command, env)
    app = ROOT / "build/bin" / ("ConvertGo.app" if goos == "darwin" else filename)
    if not app.exists():
        raise RuntimeError("Wails did not produce the requested target application")


def compute_stage_fingerprint(target, version):
    goos, _ = target.split("-")
    bundle = ROOT / "resources/ffmpeg" / target
    bundle_info = bundle / "build-info.json"
    if not bundle_info.is_file():
        return None
    if goos == "darwin":
        app_binary = ROOT / "build/bin/ConvertGo.app/Contents/MacOS/ConvertGo"
        app_plist = ROOT / "build/bin/ConvertGo.app/Contents/Info.plist"
        if not app_binary.is_file() or not app_plist.is_file():
            return None
        bin_stat = app_binary.stat()
        plist_stat = app_plist.stat()
        app_sig = [bin_stat.st_size, bin_stat.st_mtime_ns, plist_stat.st_size, plist_stat.st_mtime_ns]
    else:
        filename = "ConvertGo.exe" if goos == "windows" else "ConvertGo"
        app_binary = ROOT / "build/bin" / filename
        if not app_binary.is_file():
            return None
        bin_stat = app_binary.stat()
        app_sig = [bin_stat.st_size, bin_stat.st_mtime_ns]
    return {
        "target": target,
        "version": version,
        "app": app_sig,
        "bundle_info_sha256": digest(bundle_info),
    }


def stage_stamp_path(target):
    return HERE / "_stage" / ("." + target + ".stamp.json")


def stage(target, version):
    goos, _ = target.split("-")
    output = HERE / "_stage" / target
    stamp_path = stage_stamp_path(target)
    if output.exists():
        shutil.rmtree(output)
    stamp_path.unlink(missing_ok=True)
    output.mkdir(parents=True)
    bundle = ROOT / "resources/ffmpeg" / target
    metadata = json.loads((bundle / "build-info.json").read_text())
    if metadata["target"] != target:
        raise RuntimeError("FFmpeg bundle target does not match the application")
    if goos == "darwin":
        app = output / "ConvertGo.app"
        shutil.copytree(ROOT / "build/bin/ConvertGo.app", app, symlinks=True)
        bin_destination = app / "Contents/MacOS/resources/ffmpeg" / target
        meta_destination = app / "Contents/Resources/ffmpeg" / target
        bin_destination.mkdir(parents=True, exist_ok=True)
        meta_destination.parent.mkdir(parents=True, exist_ok=True)
        def ignore_sidecar_bins(src, names):
            if Path(src) == bundle:
                return [name for name in names if name in ("ffmpeg", "ffprobe")]
            return []
        shutil.copytree(bundle, meta_destination, ignore=ignore_sidecar_bins)
        # Non-code compliance files under Contents/Resources must never carry executable bits.
        for path in meta_destination.rglob("*"):
            if path.is_file() and not path.is_symlink():
                path.chmod(0o644)
        for name in ("ffmpeg", "ffprobe"):
            shutil.copy2(bundle / name, bin_destination / name)
            (bin_destination / name).chmod(0o755)
        (app / "Contents/MacOS/ConvertGo").chmod(0o755)
    else:
        filename = "ConvertGo.exe" if goos == "windows" else "ConvertGo"
        shutil.copy2(ROOT / "build/bin" / filename, output / filename)
        destination = output / "resources/ffmpeg" / target
        destination.parent.mkdir(parents=True, exist_ok=True)
        shutil.copytree(bundle, destination)
        # Artifact transport may discard POSIX mode bits; restore the actual executables.
        for name in ("ffmpeg", "ffprobe"):
            binary = destination / (name + (".exe" if goos == "windows" else ""))
            binary.chmod(0o755)
        if goos != "windows":
            (output / "ConvertGo").chmod(0o755)
    (output / "RUNTIME-REQUIREMENTS.txt").write_text(RUNTIME)
    (output / "RELEASE-VERSION.txt").write_text(version + "\n" + target + "\n")
    shutil.copy2(HERE / "THIRD_PARTY_NOTICES.txt", output / "FFMPEG-NOTICES.txt")
    fingerprint = compute_stage_fingerprint(target, version)
    if fingerprint is not None:
        stamp_path.write_text(json.dumps(fingerprint, sort_keys=True) + "\n")
    return output


def resolve_stage(target, version, reuse_stage=False):
    goos, _ = target.split("-")
    output = HERE / "_stage" / target
    version_file = output / "RELEASE-VERSION.txt"
    expected_release = version + "\n" + target + "\n"
    if reuse_stage:
        if not version_file.is_file() or version_file.read_text() != expected_release:
            raise RuntimeError("existing stage directory is missing or does not match requested target/version")
        return output
    stamp_path = stage_stamp_path(target)
    if output.is_dir() and version_file.is_file() and version_file.read_text() == expected_release and stamp_path.is_file():
        if goos == "darwin" and ((output / "Applications").exists() or (output / "Applications").is_symlink()):
            return stage(target, version)
        current = compute_stage_fingerprint(target, version)
        if current is not None and json.loads(stamp_path.read_text()) == current:
            return output
    return stage(target, version)


def build_nsis_script(target, version, output, installer_path):
    _, goarch = target.split("-")
    info = load_wails_info()
    vi_version = numeric_version(version) + ".0"
    display_version = version.lstrip("v")
    icon_path = nsis_compile_path(ROOT / "build/windows/icon.ico")
    out_file = nsis_compile_path(installer_path)
    stage_glob = nsis_compile_path(str(output) + "/*")
    product_name = nsis_escape(info["productName"])
    company_name = nsis_escape(info["companyName"])
    copyright_text = nsis_escape(info["copyright"])
    display_version_escaped = nsis_escape(display_version)

    arch_check = ""
    if goarch == "arm64":
        arch_check = '''  ${Unless} ${IsNativeARM64}
    IfSilent _arch_silent _arch_msg
    _arch_silent:
      SetErrorLevel 65
      Abort
    _arch_msg:
      MessageBox MB_OK|MB_ICONSTOP "ConvertGo ARM64 requires Windows on ARM64."
      Abort
  ${EndUnless}'''
    elif goarch == "amd64":
        arch_check = '''  ${If} ${IsNativeIA32}
    IfSilent _arch_silent _arch_msg
    _arch_silent:
      SetErrorLevel 65
      Abort
    _arch_msg:
      MessageBox MB_OK|MB_ICONSTOP "ConvertGo x64 requires 64-bit Windows."
      Abort
  ${EndIf}'''

    return f'''Unicode true
ManifestDPIAware true
!include "MUI2.nsh"
!include "LogicLib.nsh"
!include "WinVer.nsh"
!include "x64.nsh"
!include "FileFunc.nsh"

!define UNINST_KEY "{UNINST_KEY}"
!define MUI_ICON "{icon_path}"
!define MUI_UNICON "{icon_path}"
!define MUI_ABORTWARNING

Name "{product_name}"
OutFile "{out_file}"
InstallDir "$LOCALAPPDATA\\Programs\\ConvertGo"
InstallDirRegKey HKCU "${{UNINST_KEY}}" "InstallLocation"
RequestExecutionLevel user
SetCompressor /SOLID lzma

VIProductVersion "{vi_version}"
VIFileVersion "{vi_version}"

!insertmacro MUI_PAGE_DIRECTORY
!insertmacro MUI_PAGE_INSTFILES
!insertmacro MUI_UNPAGE_CONFIRM
!insertmacro MUI_UNPAGE_INSTFILES
!insertmacro MUI_LANGUAGE "English"

VIAddVersionKey /LANG=${{LANG_ENGLISH}} "ProductName" "{product_name}"
VIAddVersionKey /LANG=${{LANG_ENGLISH}} "CompanyName" "{company_name}"
VIAddVersionKey /LANG=${{LANG_ENGLISH}} "FileDescription" "{product_name} Setup"
VIAddVersionKey /LANG=${{LANG_ENGLISH}} "ProductVersion" "{display_version_escaped}"
VIAddVersionKey /LANG=${{LANG_ENGLISH}} "FileVersion" "{display_version_escaped}"
VIAddVersionKey /LANG=${{LANG_ENGLISH}} "LegalCopyright" "{copyright_text}"

!macro CheckAppNotRunning LOCK_ID ACTION_VERB
  _check_lock_${{LOCK_ID}}:
  IfFileExists "$INSTDIR\\ConvertGo.exe" 0 _lock_ok_${{LOCK_ID}}
  ClearErrors
  FileOpen $0 "$INSTDIR\\ConvertGo.exe" a
  IfErrors _locked_${{LOCK_ID}} _unlocked_${{LOCK_ID}}
  _unlocked_${{LOCK_ID}}:
    FileClose $0
    Goto _lock_ok_${{LOCK_ID}}
  _locked_${{LOCK_ID}}:
    IfSilent _lock_silent_${{LOCK_ID}} _lock_prompt_${{LOCK_ID}}
  _lock_silent_${{LOCK_ID}}:
    SetErrorLevel 2
    Abort
  _lock_prompt_${{LOCK_ID}}:
    MessageBox MB_RETRYCANCEL|MB_ICONEXCLAMATION "ConvertGo is currently running or its executable is locked.$\\r$\\nPlease close ConvertGo and click Retry to ${{ACTION_VERB}}, or Cancel to exit." IDRETRY _check_lock_${{LOCK_ID}}
    Abort
  _lock_ok_${{LOCK_ID}}:
!macroend

Function .onInit
  ${{Unless}} ${{AtLeastWin10}}
    IfSilent _win_silent _win_msg
    _win_silent:
      SetErrorLevel 64
      Abort
    _win_msg:
      MessageBox MB_OK|MB_ICONSTOP "ConvertGo requires Windows 10 or newer."
      Abort
  ${{EndUnless}}
{arch_check}
FunctionEnd

Section "ConvertGo"
  !insertmacro CheckAppNotRunning "install" "continue installation"
  SetOutPath "$INSTDIR"
  ; Remove any prior target-specific FFmpeg directory so cross-arch upgrades leave no orphans.
  RMDir /r "$INSTDIR\\resources\\ffmpeg"
  File /r "{stage_glob}"
  WriteUninstaller "$INSTDIR\\Uninstall.exe"
  CreateDirectory "$SMPROGRAMS\\ConvertGo"
  CreateShortcut "$SMPROGRAMS\\ConvertGo\\ConvertGo.lnk" "$INSTDIR\\ConvertGo.exe" "" "$INSTDIR\\ConvertGo.exe" 0

  ${{GetSize}} "$INSTDIR" "/S=0K" $0 $1 $2
  IntFmt $0 "0x%08X" $0
  WriteRegStr HKCU "${{UNINST_KEY}}" "DisplayName" "{product_name}"
  WriteRegStr HKCU "${{UNINST_KEY}}" "DisplayVersion" "{display_version_escaped}"
  WriteRegStr HKCU "${{UNINST_KEY}}" "Publisher" "{company_name}"
  WriteRegStr HKCU "${{UNINST_KEY}}" "DisplayIcon" "$INSTDIR\\ConvertGo.exe,0"
  WriteRegStr HKCU "${{UNINST_KEY}}" "InstallLocation" "$INSTDIR"
  WriteRegStr HKCU "${{UNINST_KEY}}" "UninstallString" '"$INSTDIR\\Uninstall.exe"'
  WriteRegStr HKCU "${{UNINST_KEY}}" "QuietUninstallString" '"$INSTDIR\\Uninstall.exe" /S'
  WriteRegDWORD HKCU "${{UNINST_KEY}}" "NoModify" 1
  WriteRegDWORD HKCU "${{UNINST_KEY}}" "NoRepair" 1
  WriteRegDWORD HKCU "${{UNINST_KEY}}" "EstimatedSize" "$0"
SectionEnd

Section "Uninstall"
  !insertmacro CheckAppNotRunning "uninstall" "continue uninstallation"
  Delete "$SMPROGRAMS\\ConvertGo\\ConvertGo.lnk"
  RMDir "$SMPROGRAMS\\ConvertGo"
  Delete "$INSTDIR\\ConvertGo.exe"
  Delete "$INSTDIR\\RUNTIME-REQUIREMENTS.txt"
  Delete "$INSTDIR\\RELEASE-VERSION.txt"
  Delete "$INSTDIR\\FFMPEG-NOTICES.txt"
  RMDir /r "$INSTDIR\\resources\\ffmpeg"
  RMDir "$INSTDIR\\resources"
  Delete "$INSTDIR\\Uninstall.exe"
  DeleteRegKey HKCU "${{UNINST_KEY}}"
  RMDir "$INSTDIR"
SectionEnd
'''


def package(target, version, reuse_stage=False):
    validate_version(version)
    output = resolve_stage(target, version, reuse_stage=reuse_stage)
    goos, goarch = target.split("-")
    assets = ROOT / "dist"
    assets.mkdir(exist_ok=True)
    prefix = "ConvertGo-" + version + "-" + target
    if goos == "darwin":
        app = output / "ConvertGo.app"
        sidecars_bin = app / "Contents/MacOS/resources/ffmpeg" / target
        sidecars_meta = app / "Contents/Resources/ffmpeg" / target
        for name in ("ffmpeg", "ffprobe"):
            run(["codesign", "--force", "--sign", "-", sidecars_bin / name])
        # Signing mutates executable bytes; regenerate their shipped hashes afterwards.
        refresh_bundle_hashes(sidecars_bin, sidecars_meta)
        run(["codesign", "--force", "--sign", "-", app])
        run(["codesign", "--verify", "--deep", "--strict", app])
        applications_link = output / "Applications"
        if applications_link.is_symlink():
            applications_link.unlink()
        applications_link.symlink_to("/Applications")
        filename = prefix + ".dmg"
        run(["hdiutil", "create", "-volname", "ConvertGo", "-srcfolder", output, "-ov", "-format", "UDZO", assets / filename])
    elif goos == "windows":
        filename = prefix + "-setup.exe"
        script = output.parent / (prefix + ".nsi")
        script.write_text(build_nsis_script(target, version, output, assets / filename))
        run(["makensis", script])
    else:
        filename = prefix + ".tar.gz"
        with tarfile.open(assets / filename, "w:gz") as archive:
            archive.add(output, arcname=prefix)
    asset = assets / filename
    (assets / (target + ".asset.json")).write_text(json.dumps({"os": goos, "arch": goarch, "filename": filename, "sha256": digest(asset), "size": asset.stat().st_size}, separators=(",", ":")) + "\n")


def refresh_bundle_hashes(binaries_dir, metadata_dir=None):
    metadata_dir = metadata_dir or binaries_dir
    path = metadata_dir / "build-info.json"
    info = json.loads(path.read_text())
    for filename in info["binaries"]:
        binary = binaries_dir / filename
        info["binaries"][filename] = {"sha256": digest(binary), "size": binary.stat().st_size}
    info["postprocessing"] = "macOS ad-hoc codesign before hashing; app bundle signed after sidecars"
    path.write_text(json.dumps(info, ensure_ascii=False, indent=2) + "\n")
    (metadata_dir / "SHA256SUMS").write_text("".join(value["sha256"] + "  " + filename + "\n" for filename, value in info["binaries"].items()))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("action", choices=("app", "package", "stage"))
    parser.add_argument("--target", choices=TARGETS, required=True)
    parser.add_argument("--version", required=True)
    parser.add_argument("--repository", default=os.environ.get("GITHUB_REPOSITORY", ""))
    parser.add_argument("--reuse-stage", action="store_true", help="Reuse an existing matching stage directory when packaging")
    args = parser.parse_args()
    if args.action == "app":
        build_app(args.target, args.version, args.repository)
    elif args.action == "stage":
        validate_version(args.version)
        stage(args.target, args.version)
    else:
        package(args.target, args.version, reuse_stage=args.reuse_stage)


if __name__ == "__main__":
    main()
