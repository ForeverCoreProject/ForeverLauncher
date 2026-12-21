// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package py

import (
	"slices"
	"strings"
)

// URLParts is what urllib.parse.urlparse returns.
type URLParts struct {
	Scheme, Netloc, Path, Params, Query, Fragment string
}

// urllib's scheme tables, copied as they are.
//
//nolint:goconst // a scheme repeats across the tables, as in urllib
var (
	usesRelative = []string{
		"", "ftp", "http", "gopher", "nntp", "imap", "wais", "file", "https", "shttp", "mms",
		"prospero", "rtsp", "rtsps", "rtspu", "sftp", "svn", "svn+ssh", "ws", "wss",
	}
	usesNetloc = []string{
		"", "ftp", "http", "gopher", "nntp", "telnet", "imap", "wais", "file", "mms", "https", "shttp",
		"snews", "prospero", "rtsp", "rtsps", "rtspu", "rsync", "svn", "svn+ssh", "sftp", "nfs", "git", "git+ssh",
		"ws", "wss", "itms-services",
	}
	usesParams = []string{
		"", "ftp", "hdl", "prospero", "http", "imap", "https", "shttp", "rtsp", "rtsps", "rtspu", "sip",
		"sips", "mms", "sftp", "tel",
	}
)

const schemeChars = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789+-."

func isC0OrSpace(r rune) bool { return r <= ' ' }

// URLSplit is urllib.parse.urlsplit(url, scheme) (Python 3.12), without its ValueError for a malformed IPv6 netloc.
func URLSplit(url, scheme string) (p URLParts) {
	url = strings.TrimLeftFunc(url, isC0OrSpace)
	url = strings.NewReplacer("\t", "", "\r", "", "\n", "").Replace(url)
	scheme = strings.TrimFunc(scheme, isC0OrSpace)
	p.Scheme = scheme
	if i := strings.IndexByte(url, ':'); i > 0 && isASCIILetter(url[0]) {
		ok := true
		for j := 0; j < i; j++ {
			if strings.IndexByte(schemeChars, url[j]) < 0 {
				ok = false
				break
			}
		}
		if ok {
			p.Scheme, url = strings.ToLower(url[:i]), url[i+1:]
		}
	}
	if strings.HasPrefix(url, "//") {
		end := len(url)
		for _, c := range "/?#" {
			if k := strings.IndexRune(url[2:], c); k >= 0 && k+2 < end {
				end = k + 2
			}
		}
		p.Netloc, url = url[2:end], url[end:]
	}
	if before, after, ok := strings.Cut(url, "#"); ok {
		url, p.Fragment = before, after
	}
	if before, after, ok := strings.Cut(url, "?"); ok {
		url, p.Query = before, after
	}
	p.Path = url
	return p
}

func isASCIILetter(c byte) bool { return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') }

// URLParse is urllib.parse.urlparse(url, scheme): urlsplit, then ";params" off the last path segment.
func URLParse(url, scheme string) URLParts {
	p := URLSplit(url, scheme)
	if slices.Contains(usesParams, p.Scheme) {
		if i := paramsAt(p.Path); i >= 0 {
			p.Path, p.Params = p.Path[:i], p.Path[i+1:]
		}
	}
	return p
}

// Unparse is urllib.parse.urlunparse.
func (p URLParts) Unparse() string {
	url := p.Path
	if p.Params != "" {
		url += ";" + p.Params
	}
	switch {
	case p.Netloc != "":
		if url != "" && url[0] != '/' {
			url = "/" + url
		}
		url = "//" + p.Netloc + url
	case strings.HasPrefix(url, "//"):
		url = "//" + url
	case p.Scheme != "" && slices.Contains(usesNetloc, p.Scheme) && (url == "" || url[0] == '/'):
		url = "//" + url
	}
	if p.Scheme != "" {
		url = p.Scheme + ":" + url
	}
	if p.Query != "" {
		url += "?" + p.Query
	}
	if p.Fragment != "" {
		url += "#" + p.Fragment
	}
	return url
}

// URLJoin is urllib.parse.urljoin(base, url).
func URLJoin(base, url string) string {
	if base == "" {
		return url
	}
	if url == "" {
		return base
	}
	b := URLParse(base, "")
	u := URLParse(url, b.Scheme)
	if u.Scheme != b.Scheme || !slices.Contains(usesRelative, u.Scheme) {
		return url
	}
	if slices.Contains(usesNetloc, u.Scheme) {
		if u.Netloc != "" {
			return u.Unparse()
		}
		u.Netloc = b.Netloc
	}
	if u.Path == "" && u.Params == "" {
		u.Path, u.Params = b.Path, b.Params
		if u.Query == "" {
			u.Query = b.Query
		}
		return u.Unparse()
	}
	baseParts := strings.Split(b.Path, "/")
	if baseParts[len(baseParts)-1] != "" {
		baseParts = baseParts[:len(baseParts)-1]
	}
	var segments []string
	if strings.HasPrefix(u.Path, "/") {
		segments = strings.Split(u.Path, "/")
	} else {
		segments = append(append([]string{}, baseParts...), strings.Split(u.Path, "/")...)
		if len(segments) > 2 {
			middle := []string{}
			for _, s := range segments[1 : len(segments)-1] {
				if s != "" {
					middle = append(middle, s)
				}
			}
			segments = append(append([]string{segments[0]}, middle...), segments[len(segments)-1])
		}
	}
	resolved := []string{}
	for _, seg := range segments {
		switch seg {
		case "..":
			if len(resolved) > 0 {
				resolved = resolved[:len(resolved)-1]
			}
		case ".":
		default:
			resolved = append(resolved, seg)
		}
	}
	if last := segments[len(segments)-1]; last == "." || last == ".." {
		resolved = append(resolved, "")
	}
	u.Path = strings.Join(resolved, "/")
	if u.Path == "" {
		u.Path = "/"
	}
	return u.Unparse()
}

// PathName is pathlib.PurePosixPath(path).name: the last component, empty and "." components ignored.
func PathName(path string) string {
	parts := strings.Split(path, "/")
	for i := len(parts) - 1; i >= 0; i-- {
		if parts[i] != "" && parts[i] != "." {
			if i == 0 && strings.HasPrefix(path, "/") {
				return ""
			}
			return parts[i]
		}
	}
	return ""
}

// paramsAt is where the last path segment's ";params" start, or -1 (urllib's _splitparams).
func paramsAt(path string) int {
	slash := max(strings.LastIndex(path, "/"), 0)
	i := strings.Index(path[slash:], ";")
	if i < 0 {
		return -1
	}
	return slash + i
}
