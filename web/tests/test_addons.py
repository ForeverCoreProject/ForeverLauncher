"""The website's addon catalog (app/addons.py): building it from zips and serving it safely."""

import hashlib
import json
import tempfile
import unittest
import zipfile
from pathlib import Path

from app import addons


def make_zip(path: Path, files: dict) -> None:
    with zipfile.ZipFile(path, "w") as z:
        for name, body in files.items():
            z.writestr(name, body)


class CatalogTest(unittest.TestCase):
    def setUp(self):
        self.dir = Path(tempfile.mkdtemp())

    def test_build_from_zip(self):
        make_zip(self.dir / "Overseer-1.0.0.zip", {
            "Overseer/Overseer.toc": "## Interface: 16001\n## Title: |cffFFD700Overseer|r GM Tools\n## Version: 1.0.0\n## Notes: GM tools\n## Author: blairham\n",
            "Overseer/Core/Init.lua": "-- hi",
        })
        (self.dir / "meta.json").write_text(json.dumps({"Overseer": {"tags": ["GM"], "homepage": "https://x.test", "evil": 1}}))
        cat = addons.build_catalog(self.dir)
        self.assertEqual(len(cat), 1)
        e = cat[0]
        self.assertEqual((e["id"], e["name"], e["version"], e["author"], e["summary"]),
                         ("Overseer", "Overseer GM Tools", "1.0.0", "blairham", "GM tools"))
        self.assertEqual(e["folders"], ["Overseer"])
        self.assertEqual(e["download"], "/addons/Overseer-1.0.0.zip")
        self.assertEqual(e["sha256"], hashlib.sha256((self.dir / "Overseer-1.0.0.zip").read_bytes()).hexdigest())
        self.assertEqual(e["tags"], ["GM"])
        self.assertNotIn("evil", e, "meta.json can only set known fields")

    def test_unsafe_zips_refused(self):
        make_zip(self.dir / "bad.zip", {"Overseer/Overseer.toc": "## Title: x", "../escape.lua": "x"})
        with self.assertRaisesRegex(ValueError, "unsafe path"):
            addons.build_catalog(self.dir)

    def test_zip_without_toc_refused(self):
        make_zip(self.dir / "notoc.zip", {"Thing/readme.txt": "x"})
        with self.assertRaisesRegex(ValueError, "no .toc"):
            addons.build_catalog(self.dir)

    def test_safe_file_names(self):
        for ok in ["Overseer-1.0.0.zip", "passport.png"]:
            self.assertTrue(addons.safe_file(ok), ok)
        for bad in ["../catalog.json", "catalog.json", ".hidden.zip", "a/b.zip", "x.exe", "..zip"]:
            self.assertFalse(addons.safe_file(bad), bad)

    def test_load_catalog_missing_or_bad(self):
        self.assertEqual(addons.load_catalog(self.dir), [])
        (self.dir / "catalog.json").write_text("{not json")
        self.assertEqual(addons.load_catalog(self.dir), [])
        (self.dir / "catalog.json").write_text('[{"id": "Overseer"}]')
        self.assertEqual(addons.load_catalog(self.dir), [{"id": "Overseer"}])


if __name__ == "__main__":
    unittest.main()
