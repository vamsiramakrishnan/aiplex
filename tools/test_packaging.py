"""Hermetic unit tests for AIPlex packaging: Homebrew formula renderer and install.sh."""

from __future__ import annotations

import hashlib
import os
import pathlib
import platform
import subprocess
import sys
import tarfile
import tempfile
import unittest

ROOT = pathlib.Path(__file__).resolve().parent.parent
sys.path.insert(0, str(ROOT / "tools"))
import homebrew_formula  # noqa: E402


def _fake_checksums(version: str) -> str:
    lines = []
    for i, (goos, goarch) in enumerate(homebrew_formula.TARGETS):
        digest = hashlib.sha256(f"{version}-{goos}-{goarch}-{i}".encode()).hexdigest()
        lines.append(f"{digest}  aiplex_{version}_{goos}_{goarch}.tar.gz")
    return "\n".join(lines) + "\n"


class HomebrewFormulaTests(unittest.TestCase):
    def test_render_cross_platform_formula(self) -> None:
        rb = homebrew_formula.render_formula("v0.1.0", _fake_checksums("0.1.0"))
        self.assertIn('class Aiplex < Formula', rb)
        self.assertIn('version "0.1.0"', rb)
        self.assertIn('strategy :github_latest', rb)
        self.assertIn('on_macos do', rb)
        self.assertIn('on_linux do', rb)
        self.assertIn('aiplex_0.1.0_darwin_arm64.tar.gz', rb)
        self.assertIn('aiplex_0.1.0_darwin_amd64.tar.gz', rb)
        self.assertIn('aiplex_0.1.0_linux_arm64.tar.gz', rb)
        self.assertIn('aiplex_0.1.0_linux_amd64.tar.gz', rb)
        self.assertIn('bin.install "aiplex"', rb)
        self.assertNotIn('aiplex-api', rb)
        self.assertIn('generate_completions_from_executable(bin/"aiplex", "completion")', rb)

    def test_missing_archive_fails_closed(self) -> None:
        partial = "\n".join(_fake_checksums("0.1.0").splitlines()[:2]) + "\n"
        with self.assertRaisesRegex(ValueError, "missing required Homebrew archive"):
            homebrew_formula.render_formula("0.1.0", partial)

    def test_invalid_version_rejected(self) -> None:
        with self.assertRaisesRegex(ValueError, "invalid version"):
            homebrew_formula.render_formula("not-a-version", _fake_checksums("0.1.0"))


class InstallScriptTests(unittest.TestCase):
    def _host_os_arch(self) -> tuple[str, str]:
        sys_os = platform.system().lower()
        mach = platform.machine().lower()
        arch = "arm64" if mach in ("arm64", "aarch64") else "amd64"
        return sys_os, arch

    def _make_fake_release(self, base: pathlib.Path, version: str, tamper: bool = False) -> pathlib.Path:
        goos, goarch = self._host_os_arch()
        ver_dir = base / f"v{version}"
        ver_dir.mkdir(parents=True)
        bin_src = base / "aiplex"
        bin_src.write_text(
            "#!/bin/sh\n"
            'if [ "$1" = "version" ]; then echo "aiplex version ' + version + '"; exit 0; fi\n'
            'if [ "$1" = "completion" ]; then echo "# completion $2"; exit 0; fi\n'
            "exit 0\n",
            encoding="utf-8",
        )
        bin_src.chmod(0o755)
        archive_name = f"aiplex_{version}_{goos}_{goarch}.tar.gz"
        archive_path = ver_dir / archive_name
        with tarfile.open(archive_path, "w:gz") as tf:
            tf.add(bin_src, arcname="aiplex")
        digest = hashlib.sha256(archive_path.read_bytes()).hexdigest()
        if tamper:
            digest = "0" * 64
        (ver_dir / "checksums.txt").write_text(f"{digest}  {archive_name}\n", encoding="utf-8")
        return archive_path

    def test_bash_syntax(self) -> None:
        res = subprocess.run(["bash", "-n", str(ROOT / "install.sh")], capture_output=True, text=True)
        self.assertEqual(res.returncode, 0, res.stderr)

    def test_dry_run_install_completions_and_uninstall(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = pathlib.Path(tmp)
            dl = root / "dl"
            install_dir = root / "bin"
            home = root / "home"
            home.mkdir()
            self._make_fake_release(dl, "0.1.0")

            env = {
                **os.environ,
                "HOME": str(home),
                "SHELL": "/bin/bash",
                # Keep completions inside the disposable HOME even on XDG desktops.
                "XDG_DATA_HOME": "",
                "XDG_CONFIG_HOME": "",
                "AIPLEX_DOWNLOAD_BASE": f"file://{dl}/",  # trailing slash tested
                "AIPLEX_INSTALL_DIR": str(install_dir),
            }

            dry = subprocess.run(
                ["bash", str(ROOT / "install.sh"), "--version", "v0.1.0", "--dry-run"],
                env=env,
                capture_output=True,
                text=True,
            )
            self.assertEqual(dry.returncode, 0, dry.stderr)
            self.assertIn("Dry run", dry.stdout)
            self.assertFalse((install_dir / "aiplex").exists())

            inst = subprocess.run(
                ["bash", str(ROOT / "install.sh"), "--version", "v0.1.0", "--completions"],
                env=env,
                capture_output=True,
                text=True,
            )
            self.assertEqual(inst.returncode, 0, inst.stderr)
            self.assertTrue((install_dir / "aiplex").exists())
            self.assertTrue((home / ".local/share/bash-completion/completions/aiplex").exists())

            uninst = subprocess.run(
                ["bash", str(ROOT / "install.sh"), "--uninstall"],
                env=env,
                capture_output=True,
                text=True,
            )
            self.assertEqual(uninst.returncode, 0, uninst.stderr)
            self.assertFalse((install_dir / "aiplex").exists())

    def test_tampered_checksum_fails_closed_without_modifying_existing_binary(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = pathlib.Path(tmp)
            dl = root / "dl"
            install_dir = root / "bin"
            install_dir.mkdir()
            existing = install_dir / "aiplex"
            existing.write_text("existing-binary", encoding="utf-8")
            home = root / "home"
            home.mkdir()
            self._make_fake_release(dl, "0.1.0", tamper=True)

            env = {
                **os.environ,
                "HOME": str(home),
                "AIPLEX_DOWNLOAD_BASE": f"file://{dl}",
                "AIPLEX_INSTALL_DIR": str(install_dir),
            }
            res = subprocess.run(
                ["bash", str(ROOT / "install.sh"), "--version", "v0.1.0"],
                env=env,
                capture_output=True,
                text=True,
            )
            self.assertNotEqual(res.returncode, 0)
            self.assertIn("checksum mismatch", res.stderr)
            self.assertEqual(existing.read_text(encoding="utf-8"), "existing-binary")


if __name__ == "__main__":
    unittest.main()
