// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package site

import (
	"crypto/md5"  //nolint:gosec // Starlette's ETag is an MD5 of the file's time and size, not a security check
	"crypto/rand" //nolint:gosec // Starlette's ETag is an MD5 of the file's time and size, not a security check
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/closer"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/py"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/pyjson"
)

// The responses below are written byte for byte as Starlette wrote them, so clients (the launcher, the game, the
// browser and its cache) see no difference.

func body(w http.ResponseWriter, status int, contentType string, b []byte) {
	h := w.Header()
	if contentType != "" {
		h.Set("Content-Type", contentType)
	}
	if status != http.StatusNoContent && status != http.StatusNotModified && status >= 200 {
		h.Set("Content-Length", strconv.Itoa(len(b)))
	}
	w.WriteHeader(status)
	write(w, b)
}

// jsonResponse is FastAPI's JSONResponse. A value Python could not write (a float out of range) is a server error, as
// it was.
func jsonResponse(w http.ResponseWriter, status int, v any) {
	b, err := pyjson.Marshal(v)
	if err != nil {
		slog.Error("response not JSON-compliant", "error", err)
		serverError(w)
		return
	}
	body(w, status, "application/json", b)
}

func serverError(w http.ResponseWriter) {
	body(w, http.StatusInternalServerError, "text/plain; charset=utf-8", []byte("Internal Server Error"))
}

func notFound(w http.ResponseWriter) {
	jsonResponse(w, http.StatusNotFound, pyjson.Obj("detail", "Not Found"))
}

func methodNotAllowed(w http.ResponseWriter, allow string) {
	if allow != "" {
		w.Header().Set("Allow", allow)
	}
	jsonResponse(w, http.StatusMethodNotAllowed, pyjson.Obj("detail", "Method Not Allowed"))
}

// redirect is Starlette's RedirectResponse: 307, the URL percent-encoded outside its delimiters.
func redirect(w http.ResponseWriter, url string) {
	w.Header().Set("Location", py.Quote(url, ":/%#?=@[]!$&'()*+,;"))
	body(w, http.StatusTemporaryRedirect, "", nil)
}

// guessType is Python's mimetypes.guess_type for the files the website serves; Starlette fell back to text/plain.
func guessType(name string) string {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".css":
		return "text/css"
	case ".js":
		return "text/javascript"
	case ".svg":
		return "image/svg+xml"
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".webp":
		return "image/webp"
	case ".gif":
		return "image/gif"
	case ".ico":
		return "image/vnd.microsoft.icon"
	case ".zip":
		return "application/zip"
	case ".json":
		return "application/json"
	case ".html", ".htm":
		return "text/html"
	case ".txt":
		return "text/plain"
	case ".crt", ".der", ".cer":
		return "application/x-x509-ca-cert"
	case ".exe":
		return octetStream
	case ".gz", ".tgz":
		return "application/x-tar" // mimetypes: "a.tar.gz" is ("application/x-tar", "gzip"); only the type is used
	}
	return "text/plain"
}

// withCharset is Starlette's rule: a text type without a charset gets "; charset=utf-8".
func withCharset(t string) string {
	if strings.HasPrefix(t, "text/") && !strings.Contains(strings.ToLower(t), "charset=") {
		return t + "; charset=utf-8"
	}
	return t
}

// statKeys are a file's Last-Modified and ETag as Starlette made them from its modification time and size.
func statKeys(info os.FileInfo) (lastModified, etag string) {
	mt := info.ModTime()
	// CPython's st_mtime is (double)sec + nsec * 1e-9
	mtime := float64(mt.Unix()) + float64(mt.Nanosecond())*1e-9
	sum := md5.Sum([]byte(pyjson.FloatRepr(mtime) + "-" + strconv.FormatInt(info.Size(), 10))) //nolint:gosec // an ETag
	return time.Unix(int64(math.Floor(mtime)), 0).UTC().Format(http.TimeFormat), `"` + hex.EncodeToString(sum[:]) + `"`
}

var rangeSpec = regexp.MustCompile(`(\d*)-(\d*)`)

type byteRange struct{ start, end int64 }

var (
	errMalformedRange = errors.New("malformed range")
	errUnsatisfiable  = errors.New("range not satisfiable")
)

// parseRange is Starlette's FileResponse._parse_range_header.
func parseRange(header string, size int64) ([]byteRange, string, error) {
	units, spec, ok := strings.Cut(header, "=")
	if !ok {
		return nil, "Malformed range header.", errMalformedRange
	}
	if strings.ToLower(py.Strip(units)) != "bytes" {
		return nil, "Only support bytes range", errMalformedRange
	}
	var ranges []byteRange
	for _, m := range rangeSpec.FindAllStringSubmatch(spec, -1) {
		a, b := m[1], m[2]
		if a == "" && b == "" {
			continue
		}
		ai, bi := digits(a), digits(b)
		r := byteRange{size, size}
		if a != "" {
			r.start = ai
		} else {
			r.start = size - bi
		}
		if a != "" && b != "" && bi < size {
			r.end = bi + 1
		}
		ranges = append(ranges, r)
	}
	if len(ranges) == 0 {
		return nil, "Range header: range must be requested", errMalformedRange
	}
	for _, r := range ranges {
		if r.start < 0 || r.start >= size {
			return nil, "", errUnsatisfiable
		}
	}
	for _, r := range ranges {
		if r.start > r.end {
			return nil, "Range header: start must be less than end", errMalformedRange
		}
	}
	if len(ranges) == 1 {
		return ranges, "", nil
	}
	var merged []byteRange
	for _, r := range ranges {
		placed := false
		for i, p := range merged {
			if r.start > p.end {
				continue
			}
			merged[i] = byteRange{min(r.start, p.start), max(r.end, p.end)}
			placed = true
			break
		}
		if !placed {
			merged = append(merged, r)
		}
	}
	return merged, "", nil
}

// fileOptions are a FileResponse's own headers.
type fileOptions struct {
	mediaType string // "" guesses from the name
	filename  string // set: Content-Disposition attachment
	static    bool   // StaticFiles: answer 304 to a matching If-None-Match or If-Modified-Since
}

// serveFile is Starlette's FileResponse (and StaticFiles' file answer): the file with its stat headers, ranges, and
// for HEAD the headers alone.
func serveFile(w http.ResponseWriter, r *http.Request, path string, o fileOptions) {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		serverError(w)
		return
	}
	h := w.Header()
	mediaType := o.mediaType
	if mediaType == "" {
		mediaType = guessType(path)
		if o.filename != "" {
			mediaType = guessType(o.filename)
		}
	}
	h.Set("Content-Type", withCharset(mediaType))
	h.Set("Accept-Ranges", "bytes")
	if o.filename != "" {
		if q := py.Quote(o.filename, "/"); q != o.filename {
			h.Set("Content-Disposition", "attachment; filename*=utf-8''"+q)
		} else {
			h.Set("Content-Disposition", `attachment; filename="`+o.filename+`"`)
		}
	}
	lastModified, etag := statKeys(info)
	h.Set("Content-Length", strconv.FormatInt(info.Size(), 10))
	h.Set("Last-Modified", lastModified)
	h.Set("ETag", etag)
	if o.static && notModified(r, lastModified, etag) {
		for k := range h {
			switch strings.ToLower(k) {
			case "cache-control", "content-location", "date", "etag", "expires", "vary":
			default:
				h.Del(k)
			}
		}
		w.WriteHeader(http.StatusNotModified)
		return
	}
	headOnly := r.Method == http.MethodHead
	rangeHeader := r.Header.Get("Range")
	ifRange := r.Header.Values("If-Range")
	if rangeHeader == "" || (len(ifRange) > 0 && ifRange[0] != lastModified && ifRange[0] != etag) {
		w.WriteHeader(http.StatusOK)
		if !headOnly {
			copyFile(w, path, 0, info.Size())
		}
		return
	}
	ranges, msg, err := parseRange(rangeHeader, info.Size())
	switch {
	case errors.Is(err, errMalformedRange):
		clear(h)
		body(w, http.StatusBadRequest, "text/plain; charset=utf-8", []byte(msg))
		return
	case errors.Is(err, errUnsatisfiable):
		clear(h)
		h.Set("Content-Range", fmt.Sprintf("*/%d", info.Size()))
		body(w, http.StatusRequestedRangeNotSatisfiable, "text/plain; charset=utf-8", nil)
		return
	}
	if len(ranges) == 1 {
		rg := ranges[0]
		h.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", rg.start, rg.end-1, info.Size()))
		h.Set("Content-Length", strconv.FormatInt(rg.end-rg.start, 10))
		w.WriteHeader(http.StatusPartialContent)
		if !headOnly {
			copyFile(w, path, rg.start, rg.end-rg.start)
		}
		return
	}
	multipartRanges(w, path, ranges, info.Size(), h.Get("Content-Type"), headOnly)
}

// multipartRanges is Starlette's multipart/byteranges answer, its boundary random as Starlette's was.
func multipartRanges(
	w http.ResponseWriter,
	path string,
	ranges []byteRange,
	size int64,
	contentType string,
	headOnly bool,
) {
	boundary := randomHex(13)
	part := func(rg byteRange) string {
		return fmt.Sprintf(
			"--%s\nContent-Type: %s\nContent-Range: bytes %d-%d/%d\n\n",
			boundary,
			contentType,
			rg.start,
			rg.end-1,
			size,
		)
	}
	h := w.Header()
	h.Set("Content-Range", "multipart/byteranges; boundary="+boundary)
	h.Set("Content-Length", strconv.FormatInt(starletteMultipartLength(ranges, boundary, contentType, size), 10))
	w.WriteHeader(http.StatusPartialContent)
	if headOnly {
		return
	}
	for _, rg := range ranges {
		write(w, []byte(part(rg)))
		copyFile(w, path, rg.start, rg.end-rg.start)
		write(w, []byte("\n"))
	}
	write(w, []byte("\n--"+boundary+"--\n"))
}

// starletteMultipartLength is the Content-Length Starlette announced for a multipart answer (generate_multipart).
func starletteMultipartLength(ranges []byteRange, boundary, contentType string, size int64) int64 {
	static := int64(44 + len(boundary) + len(contentType) + len(strconv.FormatInt(size, 10)))
	var n int64
	for _, rg := range ranges {
		n += int64(len(strconv.FormatInt(rg.start, 10))+len(strconv.FormatInt(rg.end-1, 10))) + static + rg.end - rg.start
	}
	return n + int64(5+len(boundary))
}

func copyFile(w io.Writer, path string, offset, n int64) {
	f, err := os.Open(path) //nolint:gosec // a path the handler already checked
	if err != nil {
		return
	}
	defer func() { closer.Check(f.Close()) }()
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return
	}
	if _, err := io.CopyN(w, f, n); err != nil {
		slog.Debug("response body", "error", err)
	}
}

// notModified is StaticFiles.is_not_modified.
func notModified(r *http.Request, lastModified, etag string) bool {
	if inm := r.Header.Values("If-None-Match"); len(inm) > 0 {
		for tag := range strings.SplitSeq(inm[0], ",") {
			if strings.Trim(tag, " W/") == etag {
				return true
			}
		}
	}
	if ims := r.Header.Values("If-Modified-Since"); len(ims) > 0 {
		since, err1 := http.ParseTime(ims[0])
		modified, err2 := http.ParseTime(lastModified)
		if err1 == nil && err2 == nil && !since.Before(modified) {
			return true
		}
	}
	return false
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// write sends b; a client gone mid-answer is not the website's error.
func write(w io.Writer, b []byte) {
	if _, err := w.Write(b); err != nil {
		slog.Debug("response body", "error", err)
	}
}

// digits is a run of ASCII digits as Python's int() reads it, saturated: a number past int64 is past any file's
// size, which is all a range compares it with.
func digits(s string) int64 {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil && s != "" {
		return math.MaxInt64
	}
	return n
}

// octetStream is the type of a launcher download.
const octetStream = "application/octet-stream"
