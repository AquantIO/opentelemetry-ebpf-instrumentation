// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package ebpfcommon

import (
	"encoding/binary"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Capture limits of the kernel side: k_tcp_max_len for a request, k_tcp_res_len for a reply.
const (
	pgCutRequestCapture = 256
	pgCutReplyCapture   = 128
)

var pgCutWideColumns = []string{
	"id", "customer_reference", "status", "channel", "account_id", "owner_id", "attributes", "ordered_at",
	"received_at", "delivery_status", "is_gift", "checksum", "created_at", "updated_at", "is_archived", "archived_at",
}

// pgCutLongSelect is a statement longer than the request capture, as an ORM writes it: every column by name.
func pgCutLongSelect() string {
	cols := make([]string, 0, len(pgCutWideColumns))
	for _, c := range pgCutWideColumns {
		cols = append(cols, "shop.orders."+c)
	}
	return "SELECT " + strings.Join(cols, ", ") + " FROM shop.orders WHERE shop.orders.id = $1::VARCHAR"
}

func pgCutLongInsert() string {
	return "INSERT INTO shop.orders (" + strings.Join(pgCutWideColumns[:14], ", ") + ") VALUES ($1::VARCHAR, " +
		"$2::VARCHAR, $3::VARCHAR, $4::VARCHAR, $5::VARCHAR, $6::VARCHAR, $7::JSON, $8::TIMESTAMP WITH TIME ZONE, " +
		"$9::TIMESTAMP WITH TIME ZONE, $10::VARCHAR, $11, $12::VARCHAR, $13::TIMESTAMP WITH TIME ZONE, " +
		"$14::TIMESTAMP WITH TIME ZONE) RETURNING shop.orders.created_at, shop.orders.updated_at"
}

func pgCutCapture(b []byte, limit int) []byte {
	if len(b) > limit {
		return b[:limit]
	}
	return b
}

// pgCutUnpreparedRequest is one round trip of a statement that is not prepared: Parse of the unnamed statement,
// Bind, Describe portal, Execute, Sync, as much of it as the request capture keeps.
func pgCutUnpreparedRequest(query string) []byte {
	req := postgresTestPacket(kPostgresParse, postgresParseTestBody("", query))
	req = append(req, postgresTestPacket('B', append([]byte("\x00\x00"), make([]byte, 6)...))...)
	req = append(req, postgresTestPacket('D', []byte("P\x00"))...)
	req = append(req, postgresTestPacket('E', make([]byte, 5))...)
	req = append(req, postgresTestPacket('S', nil)...)
	return pgCutCapture(req, pgCutRequestCapture)
}

// pgCutBind is a Bind of the unnamed portal to a statement, with text parameters.
func pgCutBind(statement string, params ...string) []byte {
	body := append([]byte("\x00"+statement), 0)
	body = binary.BigEndian.AppendUint16(body, 0)
	body = binary.BigEndian.AppendUint16(body, uint16(len(params)))
	for _, p := range params {
		body = binary.BigEndian.AppendUint32(body, uint32(len(p)))
		body = append(body, p...)
	}
	body = binary.BigEndian.AppendUint16(body, 0)
	return postgresTestPacket('B', body)
}

// pgCutPreparedRequest is one execution of a prepared statement: Bind, Describe portal, Execute, Sync.
func pgCutPreparedRequest(statement string, params ...string) []byte {
	req := pgCutBind(statement, params...)
	req = append(req, postgresTestPacket('D', []byte("P\x00"))...)
	req = append(req, postgresTestPacket('E', make([]byte, 5))...)
	req = append(req, postgresTestPacket('S', nil)...)
	return pgCutCapture(req, pgCutRequestCapture)
}

func pgCutRowDescription(columns []string) []byte {
	body := binary.BigEndian.AppendUint16(nil, uint16(len(columns)))
	for _, c := range columns {
		body = append(body, c...)
		body = append(body, 0)
		body = append(body, make([]byte, 18)...)
	}
	return postgresTestPacket('T', body)
}

func pgCutDataRow(values ...string) []byte {
	body := binary.BigEndian.AppendUint16(nil, uint16(len(values)))
	for _, v := range values {
		body = binary.BigEndian.AppendUint32(body, uint32(len(v)))
		body = append(body, v...)
	}
	return postgresTestPacket('D', body)
}

// pgCutReply joins reply messages and keeps what the reply capture keeps.
func pgCutReply(parts ...[]byte) []byte {
	var resp []byte
	for _, p := range parts {
		resp = append(resp, p...)
	}
	return pgCutCapture(resp, pgCutReplyCapture)
}

var (
	pgCutParseComplete = postgresTestPacket('1', nil)
	pgCutBindComplete  = postgresTestPacket('2', nil)
	pgCutLongParam     = strings.Repeat("{\"k\": \"v\"}, ", 40)
)

// A statement longer than the request capture whose reply does not show a finished command inside the reply
// capture: the BindComplete at the start of the reply is the evidence that the request carried a Bind.
func TestHandlePostgresCutParse(t *testing.T) {
	t.Run("select with a row description longer than the reply capture", func(t *testing.T) {
		row := make([]string, len(pgCutWideColumns))
		reply := pgCutReply(pgCutParseComplete, pgCutBindComplete, pgCutRowDescription(pgCutWideColumns), pgCutDataRow(row...))
		require.Len(t, reply, pgCutReplyCapture)

		span, err := handlePostgresBuffers(t, newPostgresTestContext(), pgCutUnpreparedRequest(pgCutLongSelect()), reply)

		require.NoError(t, err)
		assert.Equal(t, "SELECT", span.Method)
		assert.True(t, strings.HasPrefix(span.Statement, "SELECT shop.orders.id, "))
	})

	t.Run("insert returning a row that ends after the reply capture", func(t *testing.T) {
		ts := "2026-01-02 03:04:05.123456+00"
		reply := pgCutReply(pgCutParseComplete, pgCutBindComplete,
			pgCutRowDescription([]string{"created_at", "updated_at"}), pgCutDataRow(ts, ts))
		require.Len(t, reply, pgCutReplyCapture)

		span, err := handlePostgresBuffers(t, newPostgresTestContext(), pgCutUnpreparedRequest(pgCutLongInsert()), reply)

		require.NoError(t, err)
		assert.Equal(t, "INSERT", span.Method)
	})

	t.Run("a prepare on its own is not an execution", func(t *testing.T) {
		req := postgresTestPacket(kPostgresParse, postgresParseTestBody("stmt_1", pgCutLongSelect()))
		req = append(req, postgresTestPacket('D', []byte("Sstmt_1\x00"))...)
		req = append(req, postgresTestPacket('S', nil)...)
		reply := pgCutReply(pgCutParseComplete, postgresTestPacket('t', make([]byte, 6)), pgCutRowDescription(pgCutWideColumns))
		ctx := newPostgresTestContext()

		_, err := handlePostgresBuffers(t, ctx, pgCutCapture(req, pgCutRequestCapture), reply)
		require.ErrorIs(t, err, errIgnore)

		// the statement is known from then on, by the part of its text that was captured
		span, err := handlePostgresBuffers(t, ctx, postgresBindExecute("stmt_1"), postgresExecutedResponse())
		require.NoError(t, err)
		assert.Equal(t, "SELECT", span.Method)
	})

	t.Run("an error before BindComplete is not an execution", func(t *testing.T) {
		reply := pgCutReply(pgCutParseComplete, postgresErrorResponse("22P02", "invalid input"))

		_, err := handlePostgresBuffers(t, newPostgresTestContext(), pgCutUnpreparedRequest(pgCutLongSelect()), reply)
		require.ErrorIs(t, err, errIgnore)
	})
}

// A Bind longer than the request capture: its portal and statement names are at its start, its Execute is in the
// part that was not captured, and the reply tells whether it ran.
func TestHandlePostgresCutBind(t *testing.T) {
	executed := pgCutReply(pgCutBindComplete, postgresTestPacket('C', []byte("INSERT 0 1\x00")))

	t.Run("of a known statement is named by it", func(t *testing.T) {
		ctx := newPostgresTestContext()
		preparePostgresStatement(t, ctx, "stmt_1", "INSERT INTO orders (id, attributes) VALUES ($1, $2)")
		req := pgCutPreparedRequest("stmt_1", "42", pgCutLongParam)
		require.Len(t, req, pgCutRequestCapture)

		span, err := handlePostgresBuffers(t, ctx, req, executed)

		require.NoError(t, err)
		assert.Equal(t, "INSERT", span.Method)
		assert.Equal(t, "orders", span.Path)
		assert.Equal(t, "INSERT INTO orders (id, attributes) VALUES ($1, $2)", span.Statement)
		assert.Equal(t, "EXECUTE", span.SQLCommand)
	})

	t.Run("of an unknown statement is reported as EXECUTE without text", func(t *testing.T) {
		span, err := handlePostgresBuffers(t, newPostgresTestContext(), pgCutPreparedRequest("stmt_1", "42", pgCutLongParam), executed)

		require.NoError(t, err)
		assert.Equal(t, "EXECUTE", span.Method)
		assert.Empty(t, span.Path)
		assert.Empty(t, span.Statement)
	})

	t.Run("after its Parse in the same request", func(t *testing.T) {
		query := "INSERT INTO orders (id, attributes) VALUES ($1, $2)"
		req := postgresTestPacket(kPostgresParse, postgresParseTestBody("", query))
		req = pgCutCapture(append(req, pgCutBind("", "42", pgCutLongParam)...), pgCutRequestCapture)
		reply := pgCutReply(pgCutParseComplete, pgCutBindComplete, postgresTestPacket('C', []byte("INSERT 0 1\x00")))

		span, err := handlePostgresBuffers(t, newPostgresTestContext(), req, reply)

		require.NoError(t, err)
		assert.Equal(t, "INSERT", span.Method)
		assert.Equal(t, query, span.Statement)
	})

	t.Run("keeps the error of the reply", func(t *testing.T) {
		ctx := newPostgresTestContext()
		preparePostgresStatement(t, ctx, "stmt_1", "INSERT INTO orders (id, attributes) VALUES ($1, $2)")
		reply := pgCutReply(postgresErrorResponse("22P02", "invalid input"))

		span, err := handlePostgresBuffers(t, ctx, pgCutPreparedRequest("stmt_1", "42", pgCutLongParam), reply)

		require.NoError(t, err)
		assert.Equal(t, "INSERT", span.Method)
		assert.Equal(t, 1, span.Status)
	})

	t.Run("with the capture ending inside the Execute", func(t *testing.T) {
		ctx := newPostgresTestContext()
		preparePostgresStatement(t, ctx, "stmt_1", "UPDATE orders SET attributes = $1 WHERE id = $2")
		bind := pgCutBind("stmt_1", strings.Repeat("a", 200), "42")
		req := append(bind, postgresTestPacket('E', make([]byte, 5))...)
		req = req[:len(bind)+3]

		span, err := handlePostgresBuffers(t, ctx, req, pgCutReply(pgCutBindComplete))

		require.NoError(t, err)
		assert.Equal(t, "UPDATE", span.Method)
		assert.Equal(t, "orders", span.Path)
	})

	t.Run("without a reply that shows it ran is left to the generic matcher", func(t *testing.T) {
		reply := postgresTestPacket('S', []byte("TimeZone\x00UTC\x00"))

		_, err := handlePostgresBuffers(t, newPostgresTestContext(), pgCutPreparedRequest("stmt_1", "42", pgCutLongParam), reply)
		require.ErrorIs(t, err, errFallback)
	})

	t.Run("with the capture ending inside the statement name is left to the generic matcher", func(t *testing.T) {
		req := pgCutPreparedRequest("stmt_1", "42", pgCutLongParam)[:pgHeaderLen+4]

		_, err := handlePostgresBuffers(t, newPostgresTestContext(), req, executed)
		require.ErrorIs(t, err, errFallback)
	})

	t.Run("a cut message that follows no Bind is left to the generic matcher", func(t *testing.T) {
		describe := postgresTestPacket('D', []byte("Sstmt_1\x00"))

		_, err := handlePostgresBuffers(t, newPostgresTestContext(), describe[:len(describe)-2], executed)
		require.ErrorIs(t, err, errFallback)
	})

	t.Run("a malformed message after a Bind is left to the generic matcher", func(t *testing.T) {
		req := append(pgCutBind("stmt_1", "42"), 'E', 0, 0, 0, 1)

		_, err := handlePostgresBuffers(t, newPostgresTestContext(), req, executed)
		require.ErrorIs(t, err, errFallback)
	})

	t.Run("gives one span for one execution", func(t *testing.T) {
		ctx := newPostgresTestContext()
		spans := 0
		for _, ev := range []struct{ req, reply []byte }{
			{postgresTestPacket(kPostgresParse, postgresParseTestBody("stmt_1", "INSERT INTO orders (id, attributes) VALUES ($1, $2)")), pgCutParseComplete},
			{pgCutPreparedRequest("stmt_1", "42", pgCutLongParam), executed},
			{pgCutPreparedRequest("stmt_1", "43", pgCutLongParam), executed},
		} {
			if _, err := handlePostgresBuffers(t, ctx, ev.req, ev.reply); err == nil {
				spans++
			}
		}
		assert.Equal(t, 2, spans)
	})
}
