#!/usr/bin/env python3
"""Build and seal the pinned, private macOS arm64 PostgreSQL runtime."""

import argparse
import hashlib
import json
import os
from pathlib import Path
import platform
import re
import shutil
import subprocess
import sys
import tarfile
import tempfile
import urllib.request


VERSION = "16.15"
SOURCE_URL = f"https://ftp.postgresql.org/pub/source/v{VERSION}/postgresql-{VERSION}.tar.gz"
SOURCE_SHA256 = "4f200ca23dfb120ff9838f13ce06014aad1d3c432d16ee9f93ab2000c0eeef7b"
ROOT = Path(__file__).resolve().parents[2]
TREES = ("MacOS/pg", "Frameworks/postgresql", "Resources/postgresql")
MANIFEST = "Resources/postgresql/runtime.json"
TOOLS = ("postgres", "initdb", "pg_ctl", "pg_isready", "pg_controldata", "pg_dump", "pg_dumpall", "pg_restore", "psql")
PREFIX = "/ffuuzz-postgresql/Contents"
FLAGS = [
    f"--prefix={PREFIX}", f"--bindir={PREFIX}/MacOS/pg",
    f"--libdir={PREFIX}/Frameworks/postgresql",
    f"--datadir={PREFIX}/Resources/postgresql",
    f"--sysconfdir={PREFIX}/Resources/postgresql",
    # PG 16 rejects --without-ssl; its supported boolean spelling is openssl.
    "--without-icu", "--without-readline", "--without-openssl",
    "--without-llvm", "--without-lz4", "--without-zstd",
    "--without-gssapi", "--without-ldap", "--without-pam",
    "--without-bonjour", "--without-libxml", "--without-libxslt",
    "--without-perl", "--without-python", "--without-tcl",
    "--with-zlib", "--disable-nls", "--disable-rpath",
]
RECIPE_BYTES = Path(__file__).read_bytes()
RECIPE_SHA256 = hashlib.sha256(RECIPE_BYTES).hexdigest()


def sha256(path):
    with path.open("rb") as stream:
        return hashlib.file_digest(stream, "sha256").hexdigest()


def run(args, *, cwd=None, env=None, log=None):
    if log:
        with log.open("w") as output:
            result = subprocess.run(args, cwd=cwd, env=env, stdout=output, stderr=subprocess.STDOUT)
        if result.returncode:
            raise RuntimeError(f"{args[0]} failed; see {log}")
        return ""
    try:
        return subprocess.check_output(args, cwd=cwd, env=env, text=True, stderr=subprocess.STDOUT).strip()
    except subprocess.CalledProcessError as error:
        raise RuntimeError(f"{args[0]} failed ({error.returncode}):\n{error.output[-16000:]}") from error


def runtime_files(contents):
    found = {}
    for tree in TREES:
        base = contents / tree
        if not base.is_dir() or base.is_symlink():
            raise RuntimeError(f"missing or linked runtime directory: {base}")
        for path in sorted(base.rglob("*")):
            if path.is_symlink():
                raise RuntimeError(f"runtime symlink: {path}")
            if path.is_dir():
                continue
            if not path.is_file():
                raise RuntimeError(f"non-regular runtime file: {path}")
            relative = path.relative_to(contents).as_posix()
            if relative != MANIFEST:
                found[relative] = sha256(path)
    return found


def verify_runtime(contents):
    manifest_path = contents / MANIFEST
    if manifest_path.is_symlink():
        raise RuntimeError("linked runtime manifest")
    manifest = json.loads(manifest_path.read_text())
    expected = {"schema": 1, "version": VERSION, "major": 16, "platform": "darwin-arm64"}
    if not isinstance(manifest, dict) or set(manifest) != {*expected, "files"}:
        raise RuntimeError("unexpected runtime manifest format")
    if type(manifest["schema"]) is not int or type(manifest["major"]) is not int or any(manifest.get(k) != v for k, v in expected.items()):
        raise RuntimeError("unexpected runtime manifest format")
    if manifest["files"] != runtime_files(contents):
        raise RuntimeError("runtime file inventory or SHA-256 mismatch")
    for name in TOOLS:
        if not os.access(contents / "MacOS/pg" / name, os.X_OK):
            raise RuntimeError(f"missing executable: {name}")
    return manifest


def seal_runtime(contents):
    document = {"schema": 1, "version": VERSION, "major": 16,
                "platform": "darwin-arm64", "files": runtime_files(contents)}
    (contents / MANIFEST).write_text(json.dumps(document, indent=2, sort_keys=True) + "\n")
    verify_runtime(contents)


def macho_files(contents):
    magic = {b"\xcf\xfa\xed\xfe", b"\xfe\xed\xfa\xcf", b"\xca\xfe\xba\xbe", b"\xbe\xba\xfe\xca"}
    for relative in runtime_files(contents):
        path = contents / relative
        with path.open("rb") as source:
            if source.read(4) in magic:
                yield path


def dependencies(path):
    lines = run(["/usr/bin/otool", "-L", str(path)]).splitlines()
    return [line.strip().split(" (", 1)[0] for line in lines[1:]]


def system_library(path):
    return path.startswith("/") and os.path.normpath(path).startswith(("/usr/lib/", "/System/Library/"))


def relocate(contents):
    library_dir = contents / "Frameworks/postgresql"
    for binary in list(macho_files(contents)):
        for dependency in dependencies(binary):
            if system_library(dependency):
                continue
            if not dependency.startswith(PREFIX + "/Frameworks/postgresql/"):
                raise RuntimeError(f"unexpected build dependency: {binary}: {dependency}")
            target = library_dir / Path(dependency).name
            if not target.is_file():
                raise RuntimeError(f"unbundled dependency: {dependency}")
            replacement = "@loader_path/" + os.path.relpath(target, binary.parent)
            run(["/usr/bin/install_name_tool", "-change", dependency, replacement, str(binary)])
        identities = run(["/usr/bin/otool", "-D", str(binary)]).splitlines()[1:]
        if identities:
            run(["/usr/bin/install_name_tool", "-id", "@loader_path/" + binary.name, str(binary)])


def audit_image(binary, contents, deployment_target):
    if run(["/usr/bin/lipo", "-archs", str(binary)]) != "arm64":
        raise RuntimeError(f"not a native arm64 image: {binary}")
    for dependency in dependencies(binary):
        if system_library(dependency):
            continue
        if not dependency.startswith("@loader_path/"):
            raise RuntimeError(f"nonportable dependency: {binary}: {dependency}")
        target = (binary.parent / dependency.removeprefix("@loader_path/")).resolve()
        if not target.is_relative_to(contents.resolve()) or not target.is_file():
            raise RuntimeError(f"unconfined dependency: {dependency}")
    load_commands = run(["/usr/bin/otool", "-l", str(binary)])
    minimum = re.search(r"\bminos ([0-9.]+)", load_commands)
    if not minimum:
        minimum = re.search(r"cmd LC_VERSION_MIN_MACOSX\n\s*cmdsize \d+\n\s*version ([0-9.]+)", load_commands)
    version = lambda value: tuple((list(map(int, value.split("."))) + [0, 0])[:3])
    if not minimum or version(minimum[1]) > version(deployment_target):
        raise RuntimeError(f"image requires a newer OS than {deployment_target}: {binary}")
    for match in re.finditer(r"cmd LC_RPATH\n.*?\n\s*path (.*?) \(offset", load_commands):
        value = match[1]
        if system_library(value):
            continue
        if value.startswith(("@loader_path/", "@executable_path/")):
            base = binary.parent if value.startswith("@loader_path/") else contents / "MacOS"
            target = (base / value.split("/", 1)[1]).resolve()
            if target.is_relative_to(contents.resolve()):
                continue
        raise RuntimeError(f"nonportable rpath: {binary}: {value}")


def audit_runtime(contents):
    provenance = json.loads((contents / "Resources/postgresql/provenance.json").read_text())
    images = set(macho_files(contents))
    if any(contents / "MacOS/pg" / name not in images for name in TOOLS):
        raise RuntimeError("runtime program is not a Mach-O executable")
    for binary in sorted(images):
        audit_image(binary, contents, provenance["deployment_target"])


def sign_runtime(contents):
    for binary in macho_files(contents):
        run(["/usr/bin/codesign", "--force", "--sign", "-", "--timestamp=none", str(binary)])
        run(["/usr/bin/codesign", "--verify", "--strict", str(binary)])


def copy_regular_tree(source, destination, confined_root, ancestors=frozenset()):
    # Materialize only links whose targets stay inside this build's staged install.
    resolved = source.resolve(strict=True)
    if not resolved.is_relative_to(confined_root.resolve()):
        raise RuntimeError(f"staged link escapes the install: {source}")
    if resolved.is_dir():
        if resolved in ancestors:
            raise RuntimeError(f"staged directory link cycle: {source}")
        destination.mkdir(parents=True, exist_ok=True)
        for entry in sorted(resolved.iterdir()):
            copy_regular_tree(entry, destination / entry.name, confined_root, ancestors | {resolved})
    elif resolved.is_file():
        destination.parent.mkdir(parents=True, exist_ok=True)
        shutil.copy2(resolved, destination)
    else:
        raise RuntimeError(f"non-regular staged input: {source}")


def acquire_source(path):
    if not path.exists():
        path.parent.mkdir(parents=True, exist_ok=True)
        partial = path.with_name(path.name + ".partial")
        try:
            with urllib.request.urlopen(SOURCE_URL, timeout=60) as response, partial.open("wb") as output:
                shutil.copyfileobj(response, output)
            if sha256(partial) != SOURCE_SHA256:
                raise RuntimeError("official source SHA-256 mismatch")
            partial.replace(path)
        finally:
            partial.unlink(missing_ok=True)
    if not path.is_file() or sha256(path) != SOURCE_SHA256:
        raise RuntimeError(f"source archive SHA-256 mismatch: {path}")


def build(args):
    if sys.platform != "darwin" or platform.machine() != "arm64":
        raise RuntimeError("this recipe requires a native macOS arm64 builder")
    contents = args.contents.resolve()
    if any((contents / tree).exists() for tree in TREES):
        verify_runtime(contents)
        provenance = json.loads((contents / "Resources/postgresql/provenance.json").read_text())
        if provenance.get("deployment_target") != args.deployment_target or provenance.get("source_sha256") != SOURCE_SHA256 or provenance.get("configure") != FLAGS:
            raise RuntimeError("existing runtime has different build inputs; use a new output directory")
        audit_runtime(contents)
        print(f"Verified existing PostgreSQL runtime: {contents}", flush=True)
        return
    archive = args.source_archive.resolve()
    print(f"Checking pinned PostgreSQL {VERSION} source: {archive}", flush=True)
    acquire_source(archive)
    logs = args.log_dir.resolve()
    logs.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(prefix="ffuuzz-pg16-", dir="/private/tmp") as temporary:
        work = Path(temporary)
        with tarfile.open(archive) as source:
            source.extractall(work, filter="data")
        source = work / f"postgresql-{VERSION}"
        environment = {k: v for k, v in os.environ.items() if k not in {
            "CPATH", "C_INCLUDE_PATH", "CPLUS_INCLUDE_PATH", "LIBRARY_PATH", "DYLD_LIBRARY_PATH",
            "CFLAGS", "CPPFLAGS", "LDFLAGS", "CXXFLAGS", "PKG_CONFIG_PATH", "PKG_CONFIG_LIBDIR",
            "CONFIG_SITE", "PG_CONFIG", "MAKEFLAGS", "MFLAGS", "MAKELEVEL"}}
        environment.update({"PATH": "/usr/bin:/bin:/usr/sbin:/sbin", "CONFIG_SITE": "/dev/null",
                            "MACOSX_DEPLOYMENT_TARGET": args.deployment_target,
                            "CC": run(["/usr/bin/xcrun", "--find", "clang"]),
                            "SDKROOT": run(["/usr/bin/xcrun", "--sdk", "macosx", "--show-sdk-path"]),
                            "CFLAGS": f"-O2 -arch arm64 -mmacosx-version-min={args.deployment_target}",
                            "LDFLAGS": f"-arch arm64 -mmacosx-version-min={args.deployment_target} -Wl,-headerpad_max_install_names"})
        print(f"Configuring PostgreSQL; logs: {logs}", flush=True)
        run([str(source / "configure"), *FLAGS], cwd=source, env=environment, log=logs / "configure.log")
        config = (source / "src/include/pg_config.h").read_text()
        for macro in ("USE_ICU", "USE_OPENSSL", "USE_LLVM", "USE_LZ4", "USE_ZSTD", "ENABLE_NLS"):
            if re.search(r"^#define " + macro + r"\b", config, re.M):
                raise RuntimeError(f"minimal build unexpectedly enables {macro}")
        if not re.search(r"^#define HAVE_LIBZ 1$", config, re.M):
            raise RuntimeError("system zlib was not enabled")
        print(f"Building PostgreSQL with {args.jobs} jobs", flush=True)
        run(["/usr/bin/make", f"-j{args.jobs}"], cwd=source, env=environment, log=logs / "build.log")
        stage = work / "stage"
        run(["/usr/bin/make", "install", f"DESTDIR={stage}"], cwd=source, env=environment, log=logs / "install.log")
        install = stage / PREFIX.lstrip("/")
        candidate = work / "candidate/Contents"
        for tree in TREES:
            (candidate / tree).mkdir(parents=True, exist_ok=True)
        for name in TOOLS:
            copy_regular_tree(install / "MacOS/pg" / name, candidate / "MacOS/pg" / name, install)
        for path in sorted((install / "Frameworks/postgresql").rglob("*.dylib")):
            if path.name.startswith(("libecpg", "libpgtypes")):
                continue
            copy_regular_tree(path, candidate / "Frameworks/postgresql" / path.relative_to(install / "Frameworks/postgresql"), install)
        copy_regular_tree(install / "Resources/postgresql", candidate / "Resources/postgresql", install)
        licenses = candidate / "Resources/postgresql/licenses"
        for path in sorted(source.rglob("*")):
            if path.is_file() and path.name.upper() in {"COPYRIGHT", "COPYING", "LICENSE", "LICENCE"}:
                destination = licenses / path.relative_to(source)
                destination.parent.mkdir(parents=True, exist_ok=True)
                shutil.copy2(path, destination)
        provenance = {"version": VERSION, "source_url": SOURCE_URL, "source_sha256": SOURCE_SHA256,
                      "platform": "darwin-arm64", "deployment_target": args.deployment_target,
                      "configure": FLAGS, "compiler": run([environment["CC"], "--version"]).splitlines()[0],
                      "sdk_version": run(["/usr/bin/xcrun", "--sdk", "macosx", "--show-sdk-version"]),
                      "recipe_sha256": RECIPE_SHA256, "signing": "ad-hoc; not notarized"}
        (candidate / "Resources/postgresql/build-recipe.py").write_bytes(RECIPE_BYTES)
        (candidate / "Resources/postgresql/provenance.json").write_text(json.dumps(provenance, indent=2, sort_keys=True) + "\n")
        relocate(candidate)
        audit_runtime(candidate)
        sign_runtime(candidate)
        seal_runtime(candidate)
        contents.mkdir(parents=True, exist_ok=True)
        for tree in TREES:
            destination = contents / tree
            destination.parent.mkdir(parents=True, exist_ok=True)
            shutil.copytree(candidate / tree, destination)
        verify_runtime(contents)
        print(f"PostgreSQL runtime ready: {contents}", flush=True)
        print(f"Manifest: {contents / MANIFEST}", flush=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    if sys.version_info < (3, 12):
        parser.error("the build requires Python 3.12+; Python is not shipped in the app")
    parser.add_argument("--contents", type=Path, default=ROOT / "build/macos/PostgreSQL/Contents")
    parser.add_argument("--source-archive", type=Path, default=ROOT / f"build/macos/cache/postgresql-{VERSION}.tar.gz")
    parser.add_argument("--log-dir", type=Path, default=ROOT / "build/macos/logs/postgresql")
    parser.add_argument("--deployment-target", default=os.environ.get("MACOSX_DEPLOYMENT_TARGET", "14.0"))
    parser.add_argument("--jobs", type=int, default=min(os.cpu_count() or 2, 8))
    args = parser.parse_args()
    if args.jobs < 1 or not re.fullmatch(r"\d+\.\d+(?:\.\d+)?", args.deployment_target):
        parser.error("positive --jobs and a numeric macOS deployment target are required")
    try:
        build(args)
    except (OSError, RuntimeError, ValueError, subprocess.CalledProcessError) as error:
        parser.exit(1, f"PostgreSQL build failed: {error}\n")


if __name__ == "__main__":
    main()
