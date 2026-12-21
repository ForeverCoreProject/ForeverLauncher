// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

//go:build parity

package parity

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// fakeMySQL speaks just enough of the MySQL client/server protocol for pymysql and go-sql-driver/mysql: the
// handshake (any user and password are taken), COM_QUERY with text result sets, and the prepared statements the Go
// driver uses for a query with arguments (COM_STMT_PREPARE, COM_STMT_EXECUTE with binary result sets,
// COM_STMT_CLOSE). Every statement is logged as the text that ran, with a prepared statement's arguments written
// into it as pymysql writes them, so the two websites' statements compare as text.
type fakeMySQL struct {
	answer func(sql string) sqlAnswer
	log    []string
	addr   string
	mu     sync.Mutex
}

// sqlAnswer is a statement's result: an error, rows (each value int64, string or nil for NULL), or neither (an OK
// with one affected row).
type sqlAnswer struct {
	err     *sqlError
	columns []string
	rows    [][]any
	// unchanged is a statement that matched no row: 0 affected instead of 1
	unchanged bool
}

type sqlError struct {
	msg  string
	code uint16
}

const (
	typeLongLong  = 0x08
	typeDouble    = 0x05
	typeTiny      = 0x01
	typeNull      = 0x06
	typeVarString = 0xfd
	typeString    = 0xfe
	typeBlob      = 0xfc
	typeVarchar   = 0x0f

	statusAutocommit = 0x0002

	capLongPassword = 0x1
	capFoundRows    = 0x2
	capLongFlag     = 0x4
	capConnectDB    = 0x8
	capProtocol41   = 0x200
	capTransactions = 0x2000
	capSecure       = 0x8000
	capMultiResults = 0x20000
	capPluginAuth   = 0x80000
)

func newFakeMySQL(t *testing.T, answer func(string) sqlAnswer) *fakeMySQL {
	t.Helper()
	return newFakeMySQLAt(t, "127.0.0.1:0", answer)
}

// newFakeMySQLAt is a fake MySQL listening on addr: all interfaces for a website in a container.
func newFakeMySQLAt(t *testing.T, addr string, answer func(string) sqlAnswer) *fakeMySQL {
	t.Helper()
	l, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeMySQL{answer: answer, addr: l.Addr().String()}
	go func() {
		for id := uint32(1); ; id++ {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go f.serve(c, id)
		}
	}()
	t.Cleanup(func() { _ = l.Close() })
	return f
}

// take is the statements run since the last take.
func (f *fakeMySQL) take() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.log
	f.log = nil
	return out
}

func (f *fakeMySQL) run(sql string) sqlAnswer {
	f.mu.Lock()
	f.log = append(f.log, sql)
	f.mu.Unlock()
	return f.answer(sql)
}

// conn is one client connection: packets in and out with their sequence numbers.
type conn struct {
	r   *bufio.Reader
	w   net.Conn
	seq byte
}

func (c *conn) read() ([]byte, error) {
	var head [4]byte
	if _, err := io.ReadFull(c.r, head[:]); err != nil {
		return nil, err
	}
	n := int(head[0]) | int(head[1])<<8 | int(head[2])<<16
	c.seq = head[3] + 1
	data := make([]byte, n)
	_, err := io.ReadFull(c.r, data)
	return data, err
}

func (c *conn) write(data []byte) error {
	head := []byte{byte(len(data)), byte(len(data) >> 8), byte(len(data) >> 16), c.seq}
	c.seq++
	_, err := c.w.Write(append(head, data...))
	return err
}

func lenenc(n uint64) []byte {
	switch {
	case n < 251:
		return []byte{byte(n)}
	case n < 1<<16:
		return []byte{0xfc, byte(n), byte(n >> 8)}
	case n < 1<<24:
		return []byte{0xfd, byte(n), byte(n >> 8), byte(n >> 16)}
	}
	b := []byte{0xfe, 0, 0, 0, 0, 0, 0, 0, 0}
	binary.LittleEndian.PutUint64(b[1:], n)
	return b
}

func lenencStr(s string) []byte { return append(lenenc(uint64(len(s))), s...) }

func ok(affected uint64) []byte {
	b := append([]byte{0}, lenenc(affected)...)
	b = append(b, lenenc(0)...)
	return append(b, statusAutocommit, 0, 0, 0)
}

func eof() []byte { return []byte{0xfe, 0, 0, statusAutocommit, 0} }

func errPacket(e *sqlError) []byte {
	b := []byte{0xff, byte(e.code), byte(e.code >> 8), '#'}
	b = append(b, "42S02"...)
	return append(b, e.msg...)
}

func (f *fakeMySQL) serve(nc net.Conn, id uint32) {
	defer nc.Close()
	c := &conn{r: bufio.NewReader(nc), w: nc}
	caps := uint32(capLongPassword | capFoundRows | capLongFlag | capConnectDB | capProtocol41 | capTransactions |
		capSecure | capMultiResults | capPluginAuth)
	hello := []byte{10}
	hello = append(hello, "8.0.40-parity\x00"...)
	hello = binary.LittleEndian.AppendUint32(hello, id)
	hello = append(hello, "abcdefgh"...)
	hello = append(hello, 0, byte(caps), byte(caps>>8), 255, statusAutocommit, 0, byte(caps>>16), byte(caps>>24), 21)
	hello = append(hello, make([]byte, 10)...)
	hello = append(hello, "ijklmnopqrst\x00"...)
	hello = append(hello, "mysql_native_password\x00"...)
	if c.write(hello) != nil {
		return
	}
	if _, err := c.read(); err != nil {
		return
	}
	if c.write(ok(0)) != nil {
		return
	}
	statements := map[uint32]string{}
	for next := uint32(1); ; {
		data, err := c.read()
		if err != nil || len(data) == 0 {
			return
		}
		switch data[0] {
		case 0x01: // COM_QUIT
			return
		case 0x03: // COM_QUERY
			err = f.respond(c, f.run(string(data[1:])), false)
		case 0x16: // COM_STMT_PREPARE
			sql := string(data[1:])
			id := next
			next++
			statements[id] = sql
			params := strings.Count(sql, "?")
			p := []byte{0}
			p = binary.LittleEndian.AppendUint32(p, id)
			p = append(p, 0, 0, byte(params), byte(params>>8), 0, 0, 0)
			err = c.write(p)
			for i := 0; i < params && err == nil; i++ {
				err = c.write(column("?", typeVarString))
			}
			if params > 0 && err == nil {
				err = c.write(eof())
			}
		case 0x17: // COM_STMT_EXECUTE
			id := binary.LittleEndian.Uint32(data[1:5])
			sql, perr := interpolate(statements[id], data[10:])
			if perr != nil {
				err = c.write(errPacket(&sqlError{perr.Error(), 1210}))
				break
			}
			err = f.respond(c, f.run(sql), true)
		case 0x19: // COM_STMT_CLOSE: no answer
			delete(statements, binary.LittleEndian.Uint32(data[1:5]))
		default: // COM_PING, COM_INIT_DB, COM_STMT_RESET, ...
			err = c.write(ok(0))
		}
		if err != nil {
			return
		}
	}
}

func column(name string, typ byte) []byte {
	b := lenencStr("def")
	for _, s := range []string{"", "t", "t", name, name} {
		b = append(b, lenencStr(s)...)
	}
	charset := byte(255) // utf8mb4
	if typ == typeLongLong {
		charset = 63 // binary
	}
	b = append(b, 0x0c, charset, 0, 0, 1, 0, 0, typ, 0, 0, 0, 0, 0)
	return b
}

func typeOf(v any) byte {
	if _, isInt := v.(int64); isInt {
		return typeLongLong
	}
	return typeVarString
}

func (f *fakeMySQL) respond(c *conn, a sqlAnswer, binaryRows bool) error {
	if a.err != nil {
		return c.write(errPacket(a.err))
	}
	if a.columns == nil {
		if a.unchanged {
			return c.write(ok(0))
		}
		return c.write(ok(1))
	}
	if err := c.write(lenenc(uint64(len(a.columns)))); err != nil {
		return err
	}
	// a column's type is its first row's value's, VAR_STRING when no row says
	types := make([]byte, len(a.columns))
	for i := range a.columns {
		types[i] = typeVarString
		for _, row := range a.rows {
			if row[i] != nil {
				types[i] = typeOf(row[i])
				break
			}
		}
	}
	for i, name := range a.columns {
		if err := c.write(column(name, types[i])); err != nil {
			return err
		}
	}
	if err := c.write(eof()); err != nil {
		return err
	}
	for _, row := range a.rows {
		var b []byte
		if binaryRows {
			bitmap := make([]byte, (len(row)+7+2)/8)
			var values []byte
			for i, v := range row {
				switch t := v.(type) {
				case nil:
					bitmap[(i+2)/8] |= 1 << ((i + 2) % 8)
				case int64:
					values = binary.LittleEndian.AppendUint64(values, uint64(t))
				case string:
					values = append(values, lenencStr(t)...)
				}
			}
			b = append(append([]byte{0}, bitmap...), values...)
		} else {
			for _, v := range row {
				switch t := v.(type) {
				case nil:
					b = append(b, 0xfb)
				case int64:
					b = append(b, lenencStr(strconv.FormatInt(t, 10))...)
				case string:
					b = append(b, lenencStr(t)...)
				}
			}
		}
		if err := c.write(b); err != nil {
			return err
		}
	}
	return c.write(eof())
}

// escape is pymysql's escape_string: the string literal it writes into a statement.
func escape(s string) string {
	var b strings.Builder
	b.WriteByte('\'')
	for i := range len(s) {
		switch ch := s[i]; ch {
		case 0:
			b.WriteString(`\0`)
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case 0x1a:
			b.WriteString(`\Z`)
		case '"':
			b.WriteString(`\"`)
		case '\'':
			b.WriteString(`\'`)
		default:
			b.WriteByte(ch)
		}
	}
	b.WriteByte('\'')
	return b.String()
}

// interpolate writes a COM_STMT_EXECUTE's arguments into its statement as pymysql would have.
func interpolate(sql string, data []byte) (string, error) {
	params := strings.Count(sql, "?")
	if params == 0 {
		return sql, nil
	}
	bitmap := data[:(params+7)/8]
	data = data[(params+7)/8:]
	if len(data) == 0 || data[0] != 1 {
		return "", errors.New("parameters not bound")
	}
	types := data[1 : 1+2*params]
	data = data[1+2*params:]
	values := make([]string, params)
	for i := range params {
		if bitmap[i/8]&(1<<(i%8)) != 0 {
			values[i] = "NULL"
			continue
		}
		switch types[2*i] {
		case typeNull:
			values[i] = "NULL"
		case typeLongLong:
			n := binary.LittleEndian.Uint64(data)
			data = data[8:]
			if types[2*i+1]&0x80 != 0 {
				values[i] = strconv.FormatUint(n, 10)
			} else {
				values[i] = strconv.FormatInt(int64(n), 10)
			}
		case typeTiny:
			values[i] = strconv.Itoa(int(data[0]))
			data = data[1:]
		case typeDouble:
			s := strconv.FormatFloat(math.Float64frombits(binary.LittleEndian.Uint64(data)), 'g', -1, 64)
			data = data[8:]
			if !strings.ContainsAny(s, "e") {
				s += "e0"
			}
			values[i] = s
		case typeString, typeVarString, typeVarchar, typeBlob:
			n, size := readLenenc(data)
			values[i] = escape(string(data[size : size+int(n)]))
			data = data[size+int(n):]
		default:
			return "", fmt.Errorf("parameter type %#x", types[2*i])
		}
	}
	var b strings.Builder
	i := 0
	for _, r := range sql {
		if r == '?' {
			b.WriteString(values[i])
			i++
			continue
		}
		b.WriteRune(r)
	}
	return b.String(), nil
}

func readLenenc(b []byte) (uint64, int) {
	switch b[0] {
	case 0xfc:
		return uint64(binary.LittleEndian.Uint16(b[1:])), 3
	case 0xfd:
		return uint64(b[1]) | uint64(b[2])<<8 | uint64(b[3])<<16, 4
	case 0xfe:
		return binary.LittleEndian.Uint64(b[1:]), 9
	}
	return uint64(b[0]), 1
}
