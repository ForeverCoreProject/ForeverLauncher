"""Decoding Passport codes. The fixture is a real code made by Passport's own tests (tests/fixtures/thrall.code,
copied from the Passport repository; refresh both together when the format changes)."""

import json
import pathlib
import unittest

from app.transfer import codec

FIX = pathlib.Path(__file__).parent / "fixtures"
CODE = (FIX / "thrall.code").read_text()
JSON = (FIX / "thrall.json").read_text()


class DecodeTest(unittest.TestCase):
    def test_real_code(self):
        data = codec.decode(CODE)
        self.assertEqual(data, json.loads(JSON))
        self.assertEqual(data["character"]["name"], "Thrall")
        self.assertEqual(data["quests"]["completed"], [5, 7, 33])

    def test_whitespace_ignored(self):
        mangled = " \r\n".join(CODE[i:i + 7] for i in range(0, len(CODE), 7))
        self.assertEqual(codec.decode(mangled)["character"]["name"], "Thrall")

    def test_cut_short(self):
        with self.assertRaises(codec.CodeError):
            codec.decode(CODE[:-40])

    def test_not_a_code(self):
        with self.assertRaisesRegex(codec.CodeError, "isn't a Passport code"):
            codec.decode("hello")

    def test_other_version_refused(self):
        with self.assertRaisesRegex(codec.CodeError, "different Passport version"):
            codec.decode(CODE.replace("PASSPORT:1:", "PASSPORT:2:", 1))

    def test_checksum_is_checked(self):
        # A valid payload under the wrong checksum: only the checksum can catch it.
        head, body = CODE.split("\n", 1)
        wrong = head[:11] + ("00000000" if head[11:19] != "00000000" else "11111111") + ":"
        with self.assertRaisesRegex(codec.CodeError, "checksum"):
            codec.decode(wrong + "\n" + body)

    def test_foreign_character(self):
        with self.assertRaisesRegex(codec.CodeError, "doesn't belong"):
            codec.decode(CODE.rstrip() + "!")


if __name__ == "__main__":
    unittest.main()
