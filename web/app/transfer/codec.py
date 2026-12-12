"""Reading a Passport code (the in-game exporter's output).

The format is Passport's docs/FORMAT.md, version 1:

    PASSPORT:<version>:<adler32 of the JSON, 8 hex>:<payload>

payload = LibDeflate's EncodeForPrint over raw DEFLATE of the JSON: bytes packed little-endian into 6-bit
groups over a-z A-Z 0-9 ( ). Whitespace anywhere in a code is ignored.

The checksum catches a code cut short or garbled when copied. It does not stop a player editing a code on purpose
(they can recompute it), which is why transfers are reviewed and every value is checked against the server.
"""

from __future__ import annotations

import json
import re
import zlib

FORMAT_VERSION = 1
ALPHABET = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789()"
_VALUE = {c: i for i, c in enumerate(ALPHABET)}
_CODE = re.compile(r"PASSPORT:(\d+):([0-9a-fA-F]{8}):(.+)")
MAX_CODE_CHARS = 2_000_000  # far above any real character; refuses absurd uploads before decoding
MAX_JSON_BYTES = 8_000_000


class CodeError(ValueError):
    """A code that can't be read; the message is fit to show a player or GM."""


def _decode_for_print(payload: str) -> bytes:
    out = bytearray()
    cache = bits = 0
    for ch in payload:
        v = _VALUE.get(ch)
        if v is None:
            raise CodeError("The code has a character that doesn't belong in it (it may have been changed).")
        cache |= v << bits
        bits += 6
        while bits >= 8:
            out.append(cache & 0xFF)
            cache >>= 8
            bits -= 8
    return bytes(out)


def decode(code: str) -> dict:
    """Return the character data in a Passport code, or raise CodeError saying why not."""
    if len(code) > MAX_CODE_CHARS:
        raise CodeError("That is far too long to be a Passport code.")
    m = _CODE.fullmatch(re.sub(r"\s+", "", code))
    if not m:
        raise CodeError("This isn't a Passport code.")
    version, checksum, payload = int(m.group(1)), m.group(2).lower(), m.group(3)
    if version != FORMAT_VERSION:
        raise CodeError(f"This code is from a different Passport version ({version}); this server reads version {FORMAT_VERSION}.")
    raw = _decode_for_print(payload)
    try:
        d = zlib.decompressobj(-15)
        text = d.decompress(raw, MAX_JSON_BYTES)
        if d.unconsumed_tail:
            raise CodeError("The code is too large to be a character.")
    except zlib.error:
        raise CodeError("The code is damaged (it may have been cut short when copying).") from None
    if f"{zlib.adler32(text):08x}" != checksum:
        raise CodeError("The code doesn't match its checksum (it was changed or cut short).")
    try:
        data = json.loads(text)
    except ValueError:
        raise CodeError("The code's contents can't be read.") from None
    if not isinstance(data, dict) or data.get("format") != FORMAT_VERSION or not isinstance(data.get("character"), dict):
        raise CodeError("The code doesn't hold a character.")
    return data
