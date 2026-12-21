// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package pyyaml

import "regexp"

// PyYAML's implicit resolvers (resolver.py, YAML 1.1), each tried only for the first characters it lists, in the
// order they were added. Python's $ also matches before a final newline.
type resolver struct {
	re    *regexp.Regexp
	tag   string
	first string
}

const end = `\n?\z`

// The tags of PyYAML's implicit resolvers, without their tag:yaml.org,2002: prefix.
const (
	tagStr       = "str"
	tagNull      = "null"
	tagInt       = "int"
	tagFloat     = "float"
	tagTimestamp = "timestamp"
)

var resolvers = []resolver{
	{
		regexp.MustCompile(`^(?:yes|Yes|YES|no|No|NO|true|True|TRUE|false|False|FALSE|on|On|ON|off|Off|OFF)` + end),
		"bool", "yYnNtTfFoO",
	},
	{
		regexp.MustCompile(`^(?:[-+]?(?:[0-9][0-9_]*)\.[0-9_]*(?:[eE][-+][0-9]+)?|\.[0-9][0-9_]*(?:[eE][-+][0-9]+)?` +
			`|[-+]?[0-9][0-9_]*(?::[0-5]?[0-9])+\.[0-9_]*|[-+]?\.(?:inf|Inf|INF)|\.(?:nan|NaN|NAN))` + end),
		tagFloat, "-+0123456789.",
	},
	{
		regexp.MustCompile(`^(?:[-+]?0b[0-1_]+|[-+]?0[0-7_]+|[-+]?(?:0|[1-9][0-9_]*)|[-+]?0x[0-9a-fA-F_]+` +
			`|[-+]?[1-9][0-9_]*(?::[0-5]?[0-9])+)` + end),
		tagInt, "-+0123456789",
	},
	{regexp.MustCompile(`^(?:<<)` + end), "merge", "<"},
	{regexp.MustCompile(`^(?:~|null|Null|NULL|)` + end), tagNull, "~nN"},
	{timestampRE, tagTimestamp, "0123456789"},
	{regexp.MustCompile(`^=` + end), "value", "="},
	{regexp.MustCompile(`^(?:!|&|\*)` + end), "yaml", "!&*"},
}

var timestampRE = regexp.MustCompile(`^(?P<year>[0-9][0-9][0-9][0-9])-(?P<month>[0-9][0-9]?)-(?P<day>[0-9][0-9]?)` +
	`(?:(?:[Tt]|[ \t]+)(?P<hour>[0-9][0-9]?):(?P<minute>[0-9][0-9]):(?P<second>[0-9][0-9])` +
	`(?:\.(?P<fraction>[0-9]*))?` +
	`(?:[ \t]*(?P<tz>Z|(?P<tz_sign>[-+])(?P<tz_hour>[0-9][0-9]?)(?::(?P<tz_minute>[0-9][0-9]))?))?)?` + end)

// Resolve is the tag (without its tag:yaml.org,2002: prefix) PyYAML gives a plain scalar: "str" when no implicit
// resolver claims it.
func Resolve(value string) string {
	if value == "" {
		return tagNull // the null resolver is also registered for the empty string
	}
	first := value[0]
	for _, r := range resolvers {
		for i := 0; i < len(r.first); i++ {
			if r.first[i] == first {
				if r.re.MatchString(value) {
					return r.tag
				}
				break
			}
		}
	}
	return tagStr
}
