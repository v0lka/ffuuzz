"""Contract and confinement checks for the macOS runtime packager."""

import json
from pathlib import Path
import tempfile
import unittest

import build_postgres as pg


class RuntimeManifestTests(unittest.TestCase):
    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory(prefix="ffuuzz-package-test-")
        self.addCleanup(self.temporary.cleanup)
        self.contents = Path(self.temporary.name) / "Contents"
        for tree in pg.TREES:
            (self.contents / tree).mkdir(parents=True)
        for name in pg.TOOLS:
            path = self.contents / "MacOS/pg" / name
            path.write_bytes(b"test executable")
            path.chmod(0o755)
        (self.contents / "Resources/postgresql/provenance.json").write_text("{}\n")
        pg.seal_runtime(self.contents)

    def test_manifest_has_only_the_storage_contract_fields(self):
        document = pg.verify_runtime(self.contents)
        self.assertEqual(set(document), {"schema", "version", "major", "platform", "files"})
        self.assertNotIn(pg.MANIFEST, document["files"])
        self.assertIn("Resources/postgresql/provenance.json", document["files"])

    def test_content_mutation_is_rejected(self):
        (self.contents / "MacOS/pg/postgres").write_bytes(b"changed")
        with self.assertRaisesRegex(RuntimeError, "SHA-256 mismatch"):
            pg.verify_runtime(self.contents)

    def test_added_runtime_file_is_rejected(self):
        (self.contents / "Resources/postgresql/unlisted").write_text("new")
        with self.assertRaisesRegex(RuntimeError, "inventory"):
            pg.verify_runtime(self.contents)

    def test_removed_runtime_file_is_rejected(self):
        (self.contents / "MacOS/pg/postgres").unlink()
        with self.assertRaisesRegex(RuntimeError, "inventory"):
            pg.verify_runtime(self.contents)

    def test_links_are_rejected_even_when_content_is_identical(self):
        target = self.contents / "MacOS/pg/postgres"
        target.unlink()
        target.symlink_to("initdb")
        with self.assertRaisesRegex(RuntimeError, "symlink"):
            pg.verify_runtime(self.contents)

    def test_unknown_manifest_fields_are_rejected(self):
        path = self.contents / pg.MANIFEST
        document = json.loads(path.read_text())
        document["provenance"] = "not part of the storage contract"
        path.write_text(json.dumps(document))
        with self.assertRaisesRegex(RuntimeError, "format"):
            pg.verify_runtime(self.contents)

    def test_boolean_schema_is_not_an_integer(self):
        path = self.contents / pg.MANIFEST
        document = json.loads(path.read_text())
        document["schema"] = True
        path.write_text(json.dumps(document))
        with self.assertRaisesRegex(RuntimeError, "format"):
            pg.verify_runtime(self.contents)

    def test_copy_materializes_confined_file_links(self):
        stage = Path(self.temporary.name) / "stage"
        stage.mkdir()
        (stage / "real").write_bytes(b"dependency")
        (stage / "alias").symlink_to("real")
        target = Path(self.temporary.name) / "materialized"
        pg.copy_regular_tree(stage / "alias", target, stage)
        self.assertFalse(target.is_symlink())
        self.assertEqual(target.read_bytes(), b"dependency")

    def test_copy_rejects_links_outside_stage(self):
        stage = Path(self.temporary.name) / "stage"
        stage.mkdir()
        outside = Path(self.temporary.name) / "outside"
        outside.write_bytes(b"private")
        (stage / "alias").symlink_to(outside)
        with self.assertRaisesRegex(RuntimeError, "escapes"):
            pg.copy_regular_tree(stage / "alias", stage / "copy", stage)

    def test_copy_rejects_directory_link_cycles(self):
        stage = Path(self.temporary.name) / "stage"
        stage.mkdir()
        (stage / "cycle").symlink_to(stage, target_is_directory=True)
        with self.assertRaisesRegex(RuntimeError, "cycle"):
            pg.copy_regular_tree(stage, Path(self.temporary.name) / "copy", stage)

    def test_unpinned_archive_is_rejected_without_fetching(self):
        archive = Path(self.temporary.name) / "source.tar.gz"
        archive.write_bytes(b"wrong source")
        with self.assertRaisesRegex(RuntimeError, "SHA-256 mismatch"):
            pg.acquire_source(archive)

    def test_system_library_paths_cannot_traverse_outside_system_roots(self):
        self.assertTrue(pg.system_library("/usr/lib/libSystem.B.dylib"))
        self.assertTrue(pg.system_library("/System/Library/Frameworks/AppKit.framework/AppKit"))
        self.assertFalse(pg.system_library("/usr/lib/../../opt/homebrew/lib/foreign.dylib"))
        self.assertFalse(pg.system_library("/usr/libexec/foreign.dylib"))


if __name__ == "__main__":
    unittest.main()
