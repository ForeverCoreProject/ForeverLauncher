"""Values from requests, logged safely: a CR or LF in an e-mail, a command or an error would otherwise start a new,
forged log line."""


def clean(value) -> str:
    """The value as one log line: CR and LF written as \\r and \\n."""
    return str(value).replace('\r', '\\r').replace('\n', '\\n')
