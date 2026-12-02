#!/usr/bin/env python3
"""Assemble a local ad-hoc FFUUZZ.app from the native shell and embedded SPA."""

import argparse
import json
import os
from pathlib import Path
import plistlib
import shutil
import subprocess
import sys
import tempfile

sys.dont_write_bytecode = True

from build_postgres import (MANIFEST, ROOT, TREES, audit_image, audit_runtime, run, sha256,
                            verify_runtime)


def assemble(args):
    if sys.platform != "darwin" or run(["/usr/bin/uname", "-m"]) != "arm64":
        raise RuntimeError("this app target requires a native macOS arm64 builder")
    output = args.output.absolute()
    if output.suffix != ".app" or output.is_symlink():
        raise RuntimeError("output must be an unlinked .app directory")
    if output.exists():
        raise RuntimeError("output already exists; choose a new output or explicitly remove the previous build")
    native = ROOT / "desktop/macos"
    swift_sources = sorted(native.glob("*.swift"))
    if not swift_sources:
        raise RuntimeError("desktop/macos/*.swift is missing")
    metadata = plistlib.loads((native / "Info.plist").read_bytes())
    inputs = [native / "Info.plist", *swift_sources,
              *sorted(path for path in (ROOT / "scripts/macos").glob("*.py") if not path.name.startswith("test_"))]
    input_hashes = {path.relative_to(ROOT).as_posix(): sha256(path) for path in inputs}
    if metadata.get("CFBundleExecutable") != "FFUUZZDesktop" or metadata.get("LSMinimumSystemVersion") != args.deployment_target:
        raise RuntimeError("native Info.plist executable/minimum OS must match this build target")
    if not (ROOT / "web/dist/index.html").is_file() or not (ROOT / "web/dist/assets").is_dir():
        raise RuntimeError("frontend is not built; run make build-frontend first")
    pg = args.pg_contents.resolve()
    verify_runtime(pg)
    audit_runtime(pg)
    provenance = json.loads((pg / "Resources/postgresql/provenance.json").read_text())
    if provenance.get("deployment_target") != args.deployment_target:
        raise RuntimeError("PostgreSQL deployment target differs from the native shell")
    output.parent.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(prefix=".ffuuzz-app-", dir=output.parent) as temporary:
        app = Path(temporary) / "FFUUZZ.app"
        contents = app / "Contents"
        for tree in TREES:
            destination = contents / tree
            destination.parent.mkdir(parents=True, exist_ok=True)
            shutil.copytree(pg / tree, destination)
        (contents / "Info.plist").write_bytes(plistlib.dumps(metadata))
        environment = dict(os.environ)
        environment.update({"MACOSX_DEPLOYMENT_TARGET": args.deployment_target,
                            "GOTOOLCHAIN": "local", "GOOS": "darwin", "GOARCH": "arm64"})
        print("Building the existing Go backend with embedded SPA", flush=True)
        stamp = run([args.go, "run", "./cmd/buildstamp"], cwd=ROOT, env=environment)
        if len(stamp) != 64 or any(c not in "0123456789abcdef" for c in stamp):
            raise RuntimeError("invalid backend source stamp")
        run([args.go, "build", "-trimpath", "-ldflags", f"-X ffuuzz/internal/buildinfo.SourceSHA256={stamp}",
             "-o", str(contents / "MacOS/ffuuzz-core"), "./cmd/ffuuzz"], cwd=ROOT, env=environment)
        print("Building the Swift AppKit/WebKit shell", flush=True)
        sdk = run(["/usr/bin/xcrun", "--sdk", "macosx", "--show-sdk-path"])
        module_cache = Path(temporary) / "swift-module-cache"
        run(["/usr/bin/xcrun", "swiftc", "-O", "-target", f"arm64-apple-macosx{args.deployment_target}",
             "-sdk", sdk, "-module-cache-path", str(module_cache), "-framework", "AppKit", "-framework", "WebKit",
             *map(str, swift_sources), "-o", str(contents / "MacOS/FFUUZZDesktop")], cwd=ROOT, env=environment)
        if run([args.go, "run", "./cmd/buildstamp"], cwd=ROOT, env=environment) != stamp or any(sha256(path) != input_hashes[path.relative_to(ROOT).as_posix()] for path in inputs):
            raise RuntimeError("build inputs changed during assembly; retry after sources are stable")
        receipt = {"schema": 1, "platform": "darwin-arm64", "deployment_target": args.deployment_target,
                   "backend_source_sha256": stamp, "postgres_manifest_sha256": sha256(contents / MANIFEST),
                   "inputs": input_hashes,
                   "go_version": run([args.go, "version"], env=environment),
                   "swift_version": run(["/usr/bin/xcrun", "swiftc", "--version"]),
                   "signing": "ad-hoc; not notarized; local acceptance only"}
        (contents / "Resources/build.json").write_text(json.dumps(receipt, indent=2, sort_keys=True) + "\n")
        for name in ("ffuuzz-core", "FFUUZZDesktop"):
            binary = contents / "MacOS" / name
            audit_image(binary, contents, args.deployment_target)
            run(["/usr/bin/codesign", "--force", "--sign", "-", "--timestamp=none", str(binary)])
        verify_runtime(contents)
        run(["/usr/bin/codesign", "--force", "--sign", "-", "--timestamp=none", str(app)])
        run(["/usr/bin/codesign", "--verify", "--deep", "--strict", "--verbose=2", str(app)])
        verify_runtime(contents)
        # Nothing outside this explicit bundle is copied into the deliverable.
        if any(path.name in {"node_modules", ".env", ".local", "artifacts"} for path in app.rglob("*")):
            raise RuntimeError("private or development content entered the app")
        app.rename(output)
    print(f"App ready: {output}", flush=True)
    print("Ad-hoc local build; Developer ID/notarization remains a release gate.", flush=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--output", type=Path, default=ROOT / "build/macos/FFUUZZ.app")
    parser.add_argument("--pg-contents", type=Path, default=ROOT / "build/macos/PostgreSQL/Contents")
    parser.add_argument("--deployment-target", default=os.environ.get("MACOSX_DEPLOYMENT_TARGET", "14.0"))
    parser.add_argument("--go", default=os.environ.get("GO", "go"))
    args = parser.parse_args()
    try:
        assemble(args)
    except (OSError, RuntimeError, ValueError, subprocess.CalledProcessError) as error:
        parser.exit(1, f"App build failed: {error}\n")


if __name__ == "__main__":
    main()
