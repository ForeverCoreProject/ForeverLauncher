"""Every allowlist regex rejects a trailing newline. With `$`, Python's re also matches just before a final "\n", so
"password\n" passed PASSWORD_RE into a SOAP command and "realm\n" passed REALM_NAME_RE into the forever-env
ConfigMap as a second line. The validators end in \\Z instead; these cases fail on the old anchors."""

import unittest

from app import addons, admin, community, curseforge, logsafe, main, patchnotes, settings, updates

CASES = [
    (main.EMAIL_RE, "player@example.com"),
    (main.PASSWORD_RE, "correcthorse"),
    (main.BATTLETAG_NAME_RE, "Arthas"),
    (addons.SAFE_FILE, "Passport.zip"),
    (addons.SAFE_FOLDER, "Passport"),
    (curseforge.SAFE_FOLDER, "Details"),
    (community.REPO, "funkydude/BugSack"),
    (patchnotes.REPO, "blairham/ForeverCore"),
    (admin.TOKEN_RE, "a" * 64),
    (settings.REALM_NAME_RE, "Forever"),
    (settings.MODEL_RE, "gemma4:12b"),
    (settings.BUILDS_RE, "71346,70450"),
    (updates.NAME, "Forever.Launcher.app.tar.gz"),
    (updates.PART, "aarch64"),
]


class ValidatorsTest(unittest.TestCase):
    def test_valid_values_still_pass(self):
        for regex, good in CASES:
            with self.subTest(regex.pattern):
                self.assertTrue(regex.match(good))

    def test_a_trailing_newline_is_refused(self):
        for regex, good in CASES:
            for bad in (good + "\n", good + "\r\n"):
                with self.subTest(regex.pattern, value=bad):
                    self.assertIsNone(regex.match(bad))

    def test_safe_file_refuses_a_newline_name(self):
        self.assertFalse(addons.safe_file("Passport.zip\n"))

    def test_settings_refuse_a_value_that_would_add_a_configmap_line(self):
        for key, good in (("REALM_NAME", "Forever"), ("BOT_BRIDGE_MODEL", "gemma4:12b")):
            with self.subTest(key):
                self.assertEqual(settings.validate(settings.BY_KEY[key], good), good)
                with self.assertRaises(settings.Invalid):
                    settings.validate(settings.BY_KEY[key], good + "\n")


class LogSafeTest(unittest.TestCase):
    def test_line_breaks_cannot_forge_a_log_line(self):
        self.assertEqual(logsafe.clean("a@b.c\n2026 INFO admin root: restart"), "a@b.c\\n2026 INFO admin root: restart")
        self.assertEqual(logsafe.clean("x\r\ny"), "x\\r\\ny")
        self.assertEqual(logsafe.clean(3), "3")


if __name__ == "__main__":
    unittest.main()
