// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package ebpfcommon

import (
	"encoding/binary"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.opentelemetry.io/obi/pkg/appolly/app/request"
	"go.opentelemetry.io/obi/pkg/config"
	"go.opentelemetry.io/obi/pkg/internal/largebuf"
)

func truncatedPostgresParse(query string) ([]byte, string) {
	packet := postgresTestPacket(kPostgresParse, postgresParseTestBody("", query))
	capture := packet[:256]

	return capture, string(capture[pgHeaderLen+1:])
}

func postgresErrorResponse(sqlState, message string) []byte {
	body := append([]byte{'C'}, sqlState...)
	body = append(body, 0, 'M')
	body = append(body, message...)
	body = append(body, 0, 0)

	return postgresTestPacket('E', body)
}

func newPostgresTestContext() *EBPFParseContext {
	return NewEBPFParseContext(&config.EBPFTracer{
		CouchbaseDBCacheSize:                16,
		MySQLPreparedStatementsCacheSize:    16,
		PostgresPreparedStatementsCacheSize: 16,
		MSSQLPreparedStatementsCacheSize:    16,
		KafkaTopicUUIDCacheSize:             16,
		MongoRequestsCacheSize:              16,
	}, nil, nil)
}

func TestHandlePostgresTruncatedParse(t *testing.T) {
	query := "SELECT * FROM restaurants /*" + strings.Repeat("x", 300) + "*/"
	parseCapture, capturedQuery := truncatedPostgresParse(query)
	parseOnlyResponse := postgresTestPacket('1', nil)

	t.Run("caches prepare without creating a span", func(t *testing.T) {
		ctx := newPostgresTestContext()
		event := &TCPRequestInfo{}

		span, err := handlePostgres(
			ctx,
			event,
			largebuf.NewLargeBufferFrom(parseCapture),
			largebuf.NewLargeBufferFrom(parseOnlyResponse),
		)

		require.ErrorIs(t, err, errIgnore)
		assert.Empty(t, span)
		stmt, found := ctx.postgresPreparedStatements.Get(postgresPreparedStatementsKey{
			connInfo: event.ConnInfo,
			stmtName: "",
		})
		require.True(t, found)
		assert.Equal(t, capturedQuery, stmt)
	})

	t.Run("reuses cached statement on later executions", func(t *testing.T) {
		ctx := newPostgresTestContext()
		event := &TCPRequestInfo{}

		_, err := handlePostgres(
			ctx,
			event,
			largebuf.NewLargeBufferFrom(parseCapture),
			largebuf.NewLargeBufferFrom(parseOnlyResponse),
		)
		require.ErrorIs(t, err, errIgnore)

		bindAndExecute := append(
			postgresTestPacket('B', make([]byte, 8)),
			postgresTestPacket('E', make([]byte, 5))...,
		)
		executedResponse := append(
			postgresTestPacket('2', nil),
			postgresTestPacket('C', []byte("SELECT 1\x00"))...,
		)

		span, err := handlePostgres(
			ctx,
			event,
			largebuf.NewLargeBufferFrom(bindAndExecute),
			largebuf.NewLargeBufferFrom(executedResponse),
		)

		require.NoError(t, err)
		assert.Equal(t, "SELECT", span.Method)
		assert.Equal(t, "restaurants", span.Path)
		assert.Equal(t, capturedQuery, span.Statement)
		assert.Equal(t, "EXECUTE", span.SQLCommand)
	})

	t.Run("uses execution error from the reply", func(t *testing.T) {
		ctx := newPostgresTestContext()
		event := &TCPRequestInfo{}
		response := append(postgresTestPacket('1', nil), postgresTestPacket('2', nil)...)
		response = append(response, postgresErrorResponse("23505", "duplicate key")...)

		span, err := handlePostgres(
			ctx,
			event,
			largebuf.NewLargeBufferFrom(parseCapture),
			largebuf.NewLargeBufferFrom(response),
		)

		require.NoError(t, err)
		assert.Equal(t, "SELECT", span.Method)
		assert.Equal(t, "restaurants", span.Path)
		assert.Equal(t, capturedQuery, span.Statement)
		assert.Equal(t, "EXECUTE", span.SQLCommand)
		assert.Equal(t, 1, span.Status)
		assert.Equal(t, &request.SQLError{
			SQLState: "23505",
			Message:  "duplicate key",
		}, span.SQLError)
	})

	t.Run("creates a span when the reply is cut inside the row description", func(t *testing.T) {
		// A wide SELECT: ParseComplete and BindComplete fit in the captured reply, the RowDescription does not,
		// so no DataRow or CommandComplete is visible.
		response := append(postgresTestPacket('1', nil), postgresTestPacket('2', nil)...)
		response = append(response, postgresTestPacket('T', make([]byte, 700))...)

		span, err := handlePostgres(
			newPostgresTestContext(),
			&TCPRequestInfo{},
			largebuf.NewLargeBufferFrom(parseCapture),
			largebuf.NewLargeBufferFrom(response[:128]),
		)

		require.NoError(t, err)
		assert.Equal(t, "SELECT", span.Method)
		assert.Equal(t, "restaurants", span.Path)
		assert.Equal(t, capturedQuery, span.Statement)
		assert.Equal(t, "EXECUTE", span.SQLCommand)
		assert.Zero(t, span.Status)
	})

	t.Run("a cut row description without BindComplete stays a prepare", func(t *testing.T) {
		// Parse and Describe of a statement, no Bind: the server describes the rows but runs nothing.
		response := append(postgresTestPacket('1', nil), postgresTestPacket('T', make([]byte, 700))...)

		_, err := handlePostgres(
			newPostgresTestContext(),
			&TCPRequestInfo{},
			largebuf.NewLargeBufferFrom(parseCapture),
			largebuf.NewLargeBufferFrom(response[:128]),
		)

		require.ErrorIs(t, err, errIgnore)
	})

	t.Run("creates a span when the reply shows successful execution", func(t *testing.T) {
		ctx := newPostgresTestContext()
		response := append(postgresTestPacket('1', nil), postgresTestPacket('2', nil)...)
		response = append(response, postgresTestPacket('C', []byte("SELECT 1\x00"))...)

		span, err := handlePostgres(
			ctx,
			&TCPRequestInfo{},
			largebuf.NewLargeBufferFrom(parseCapture),
			largebuf.NewLargeBufferFrom(response),
		)

		require.NoError(t, err)
		assert.Equal(t, "SELECT", span.Method)
		assert.Equal(t, "restaurants", span.Path)
		assert.Equal(t, capturedQuery, span.Statement)
		assert.Equal(t, "EXECUTE", span.SQLCommand)
		assert.Zero(t, span.Status)
		assert.Nil(t, span.SQLError)
	})
}

func TestPostgresMessagesIterator(t *testing.T) {
	tests := []struct {
		name    string
		buf     []byte
		want    []postgresMessage
		wantErr bool
	}{
		{
			name: "single valid message",
			// Message: type 'Q', length 11, data "SELECT\x00"
			buf: append([]byte{'Q', 0, 0, 0, 11}, append([]byte("SELECT"), 0)...),
			want: []postgresMessage{
				{
					typ:  "QUERY",
					data: append([]byte("SELECT"), 0),
				},
			},
			wantErr: false,
		},
		{
			name: "multiple valid messages",
			buf: func() []byte {
				// First message: type 'Q', length 11, data "SELECT\x00"
				// Second message: type 'Q', length 11, data "COMMIT\x00"
				b := []byte{'Q', 0, 0, 0, 11}
				b = append(b, append([]byte("SELECT"), 0)...)
				b = append(b, 'Q', 0, 0, 0, 11)
				b = append(b, append([]byte("COMMIT"), 0)...)
				return b
			}(),
			want: []postgresMessage{
				{
					typ:  "QUERY",
					data: append([]byte("SELECT"), 0),
				},
				{
					typ:  "QUERY",
					data: append([]byte("COMMIT"), 0),
				},
			},
			wantErr: false,
		},
		{
			name:    "buffer too short for header",
			buf:     []byte{'Q', 0, 0, 0},
			want:    nil,
			wantErr: true,
		},
		{
			name: "buffer too short for message data",
			// Header says length 20, but only 10 bytes in buffer (5 header + 5 data). Only a cut Query, Parse
			// or Bind is accepted; an Execute is not.
			buf:     append([]byte{'E', 0, 0, 0, 20}, []byte("short")...),
			want:    nil,
			wantErr: true,
		},
		{
			name: "truncated Parse message",
			buf:  append([]byte{'P', 0, 0, 0, 20}, []byte("\x00SELECT")...),
			want: []postgresMessage{
				{
					typ:     "PARSE",
					data:    []byte("\x00SELECT"),
					partial: true,
				},
			},
			wantErr: false,
		},
		{
			name: "truncated Query message",
			buf:  append([]byte{'Q', 0, 0, 0, 40}, []byte("SELECT id FROM")...),
			want: []postgresMessage{
				{
					typ:     "QUERY",
					data:    []byte("SELECT id FROM"),
					partial: true,
				},
			},
			wantErr: false,
		},
		{
			name: "truncated Bind message",
			buf:  append([]byte{'B', 0, 0, 0, 40}, []byte("\x00_pg3_0\x00\x00")...),
			want: []postgresMessage{
				{
					typ:     "BIND",
					data:    []byte("\x00_pg3_0\x00\x00"),
					partial: true,
				},
			},
			wantErr: false,
		},
		{
			name: "zero length message",
			// Header says length 4 (header only, no data)
			buf: []byte{'Q', 0, 0, 0, 4},
			want: []postgresMessage{
				{
					typ:  "QUERY",
					data: []byte{},
				},
			},
			wantErr: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got []postgresMessage
			it := &postgresMessageIterator{r: largebuf.NewLargeBufferFrom(tt.buf).NewReader()}
			for {
				msg := it.next()
				if it.isEOF() {
					break
				}
				got = append(got, msg)
			}
			if tt.wantErr {
				assert.Error(t, it.err, "postgresMessageIterator should return an error for test case: %s", tt.name)
				return
			}
			require.NoError(t, it.err, "postgresMessageIterator returned unexpected error for test case: %s", tt.name)
			assert.Len(t, got, len(tt.want), "postgresMessageIterator returned unexpected number of messages for test case: %s", tt.name)
			assert.Equal(t, tt.want, got, "postgresMessageIterator returned unexpected messages for test case: %s", tt.name)
		})
	}
}

func TestPostgresMessagesIteratorNoAllocs(t *testing.T) {
	buf := func() []byte {
		// First message: type 'Q', length 11, data "SELECT\x00"
		// Second message: type 'Q', length 11, data "COMMIT\x00"
		b := []byte{'Q', 0, 0, 0, 11}
		b = append(b, append([]byte("SELECT"), 0)...)
		b = append(b, 'Q', 0, 0, 0, 11)
		b = append(b, append([]byte("COMMIT"), 0)...)
		return b
	}()

	lb := largebuf.NewLargeBufferFrom(buf)
	r := lb.NewReader()
	allocs := testing.AllocsPerRun(1000, func() {
		r.Reset()
		it := postgresMessageIterator{r: r}

		for {
			it.next()
			if it.isEOF() {
				break
			}
		}
	})

	if allocs != 0 {
		t.Errorf("MessageIterator allocated %v allocs per run; want 0", allocs)
	}
}

func TestParsePostgresBindNames(t *testing.T) {
	tests := []struct {
		name       string
		data       []byte
		wantPortal string
		wantStmt   string
		wantOK     bool
	}{
		{
			name:       "valid portal and statement",
			data:       []byte("portal\x00stmt\x00rest"),
			wantPortal: "portal",
			wantStmt:   "stmt",
			wantOK:     true,
		},
		{
			name:       "valid unnamed portal",
			data:       []byte("\x00stmt\x00rest"),
			wantPortal: "",
			wantStmt:   "stmt",
			wantOK:     true,
		},
		{
			name:       "valid unnamed portal and statement",
			data:       []byte("\x00\x00rest"),
			wantPortal: "",
			wantStmt:   "",
			wantOK:     true,
		},
		{
			name:   "empty payload",
			data:   []byte{},
			wantOK: false,
		},
		{
			name:   "missing portal terminator",
			data:   []byte("portal-without-nul"),
			wantOK: false,
		},
		{
			name:   "missing statement name",
			data:   []byte("portal\x00"),
			wantOK: false,
		},
		{
			name:       "missing statement terminator",
			data:       []byte("portal\x00stmt-without-nul"),
			wantPortal: "portal",
			wantStmt:   "stmt-without-nul",
			wantOK:     true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			portal, stmt, ok := parsePostgresBindNames(tt.data)
			assert.Equal(t, tt.wantOK, ok)
			assert.Equal(t, tt.wantPortal, portal)
			assert.Equal(t, tt.wantStmt, stmt)
		})
	}
}

func pgStartupMessage(params ...string) []byte {
	body := []byte{0, 3, 0, 0} // protocol 3.0
	for _, p := range params {
		body = append(body, p...)
		body = append(body, 0)
	}
	body = append(body, 0)
	msg := binary.BigEndian.AppendUint32(nil, uint32(4+len(body)))
	return append(msg, body...)
}

func TestParsePostgresStartup(t *testing.T) {
	tests := []struct {
		name   string
		buf    []byte
		wantDB string
		wantOK bool
	}{
		{
			name:   "database parameter",
			buf:    pgStartupMessage("user", "postgres", "database", "mydb"),
			wantDB: "mydb",
			wantOK: true,
		},
		{
			name:   "database defaults to user",
			buf:    pgStartupMessage("user", "postgres", "application_name", "psql"),
			wantDB: "postgres",
			wantOK: true,
		},
		{
			name:   "protocol 3.2",
			buf:    append([]byte{0, 0, 0, 23, 0, 3, 0, 2}, "database\x00mydb\x00\x00"...),
			wantDB: "mydb",
			wantOK: true,
		},
		{
			name: "SSLRequest is not a startup",
			// length 8, request code 80877103
			buf: []byte{0, 0, 0, 8, 0x04, 0xd2, 0x16, 0x2f},
		},
		{
			// sslmode=prefer: BPF drops the 1-byte 'N' refusal, gluing both messages
			name:   "SSLRequest glued to startup",
			buf:    append([]byte{0, 0, 0, 8, 0x04, 0xd2, 0x16, 0x2f}, pgStartupMessage("user", "postgres", "database", "sqltest")...),
			wantDB: "sqltest",
			wantOK: true,
		},
		{
			name:   "GSSENC and SSLRequest glued to startup",
			buf:    append([]byte{0, 0, 0, 8, 0x04, 0xd2, 0x16, 0x30, 0, 0, 0, 8, 0x04, 0xd2, 0x16, 0x2f}, pgStartupMessage("database", "mydb")...),
			wantDB: "mydb",
			wantOK: true,
		},
		{
			name: "SSLRequest glued to garbage",
			buf:  append([]byte{0, 0, 0, 8, 0x04, 0xd2, 0x16, 0x2f}, 0xde, 0xad, 0xbe, 0xef, 0xca, 0xfe, 0xba, 0xbe, 0xff),
		},
		{
			name: "trailing bytes rejected (Kafka-like framing)",
			buf:  append(pgStartupMessage("user", "postgres"), 0xff),
		},
		{
			name: "wrong protocol version",
			buf:  []byte{0, 0, 0, 9, 0, 2, 0, 0, 0},
		},
		{
			name: "truncated before parameters",
			buf:  []byte{0, 0, 0, 20, 0, 3, 0, 0},
		},
		{
			// cut mid-"database" pair: the explicit db name is lost, user alone must not be trusted
			name: "truncated capture does not fall back to user",
			buf: func() []byte {
				m := pgStartupMessage("user", "postgres", "database", "mydb")
				return m[:len(m)-10]
			}(),
		},
		{
			name: "truncated capture with database already captured",
			buf: func() []byte {
				m := pgStartupMessage("database", "mydb", "application_name", "psql")
				return m[:len(m)-8]
			}(),
			wantDB: "mydb",
			wantOK: true,
		},
		{
			name: "regular typed message",
			buf:  append([]byte{'Q', 0, 0, 0, 11}, append([]byte("SELECT"), 0)...),
		},
		{
			name: "empty buffer",
			buf:  nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db, ok := parsePostgresStartup(largebuf.NewLargeBufferFrom(tt.buf))
			assert.Equal(t, tt.wantOK, ok)
			assert.Equal(t, tt.wantDB, db)
		})
	}
}

func chunkedLargeBuffer(buf []byte, chunkSize int) *largebuf.LargeBuffer {
	lb := largebuf.NewLargeBuffer()
	for len(buf) > 0 {
		n := min(chunkSize, len(buf))
		lb.AppendChunk(buf[:n])
		buf = buf[n:]
	}
	return lb
}

// BPF captures can cut the StartupMessage at any byte; the parser must never
// panic and must never invent a namespace it didn't fully read
func TestParsePostgresStartupTruncationSafety(t *testing.T) {
	buffers := map[string][]byte{
		"plain":      pgStartupMessage("user", "postgres", "database", "mydb", "application_name", "psql"),
		"ssl glued":  append([]byte{0, 0, 0, 8, 0x04, 0xd2, 0x16, 0x2f}, pgStartupMessage("user", "postgres", "database", "mydb")...),
		"gssenc+ssl": append([]byte{0, 0, 0, 8, 0x04, 0xd2, 0x16, 0x30, 0, 0, 0, 8, 0x04, 0xd2, 0x16, 0x2f}, pgStartupMessage("database", "mydb")...),
		"proto 3.2":  append([]byte{0, 0, 0, 23, 0, 3, 0, 2}, "database\x00mydb\x00\x00"...),
	}

	for name, full := range buffers {
		t.Run(name, func(t *testing.T) {
			for i := range len(full) + 1 {
				prefix := full[:i]

				db, ok := parsePostgresStartup(largebuf.NewLargeBufferFrom(prefix))
				if ok {
					// only the explicitly captured name is acceptable, never a user fallback
					assert.Equal(t, "mydb", db, "prefix of %d bytes", i)
				}

				// same prefix split into tiny chunks exercises every cross-chunk read path
				cdb, cok := parsePostgresStartup(chunkedLargeBuffer(prefix, 3))
				assert.Equal(t, ok, cok, "chunked parse diverges at prefix %d", i)
				assert.Equal(t, db, cdb, "chunked parse diverges at prefix %d", i)
			}

			db, ok := parsePostgresStartup(largebuf.NewLargeBufferFrom(full))
			assert.True(t, ok)
			assert.Equal(t, "mydb", db)
		})
	}
}

func postgresBindExecute(statement string) []byte {
	bind := append([]byte("\x00"+statement+"\x00"), make([]byte, 6)...)
	return append(postgresTestPacket('B', bind), postgresTestPacket('E', make([]byte, 5))...)
}

func postgresExecutedResponse() []byte {
	return append(postgresTestPacket('2', nil), postgresTestPacket('C', []byte("SELECT 1\x00"))...)
}

func handlePostgresBuffers(t *testing.T, ctx *EBPFParseContext, req, resp []byte) (request.Span, error) {
	t.Helper()

	return handlePostgres(ctx, &TCPRequestInfo{}, largebuf.NewLargeBufferFrom(req), largebuf.NewLargeBufferFrom(resp))
}

func preparePostgresStatement(t *testing.T, ctx *EBPFParseContext, statement, query string) {
	t.Helper()

	parse := postgresTestPacket(kPostgresParse, postgresParseTestBody(statement, query))
	_, err := handlePostgresBuffers(t, ctx, parse, postgresTestPacket('1', nil))
	require.ErrorIs(t, err, errIgnore)
}

func TestHandlePostgresExecuteOfUnknownPreparedStatement(t *testing.T) {
	t.Run("is reported as EXECUTE without text", func(t *testing.T) {
		span, err := handlePostgresBuffers(t, newPostgresTestContext(), postgresBindExecute("_pg3_0"), postgresExecutedResponse())

		require.NoError(t, err)
		assert.Equal(t, request.EventTypeSQLClient, span.Type)
		assert.Equal(t, "EXECUTE", span.Method)
		assert.Empty(t, span.Path)
		assert.Empty(t, span.Statement)
		assert.Equal(t, "EXECUTE", span.SQLCommand)
	})

	t.Run("keeps the error of the reply", func(t *testing.T) {
		response := append(postgresTestPacket('2', nil), postgresErrorResponse("23505", "duplicate key")...)

		span, err := handlePostgresBuffers(t, newPostgresTestContext(), postgresBindExecute("_pg3_0"), response)

		require.NoError(t, err)
		assert.Equal(t, "EXECUTE", span.Method)
		assert.Equal(t, 1, span.Status)
		assert.Equal(t, &request.SQLError{SQLState: "23505", Message: "duplicate key"}, span.SQLError)
	})

	t.Run("several executions before Sync give one span", func(t *testing.T) {
		req := append(postgresBindExecute("_pg3_0"), postgresBindExecute("_pg3_1")...)
		req = append(req, postgresTestPacket('S', nil)...)

		span, err := handlePostgresBuffers(t, newPostgresTestContext(), req, postgresExecutedResponse())

		require.NoError(t, err)
		assert.Equal(t, "EXECUTE", span.Method)
	})

	t.Run("Describe between Bind and Execute", func(t *testing.T) {
		bind := append([]byte("\x00_pg3_0\x00"), make([]byte, 6)...)
		req := append(postgresTestPacket('B', bind), postgresTestPacket('D', []byte("P\x00"))...)
		req = append(req, postgresTestPacket('E', make([]byte, 5))...)

		span, err := handlePostgresBuffers(t, newPostgresTestContext(), req, postgresExecutedResponse())

		require.NoError(t, err)
		assert.Equal(t, "EXECUTE", span.Method)
	})

	t.Run("a later statement of the same request names the span", func(t *testing.T) {
		req := append(postgresBindExecute("_pg3_0"),
			postgresTestPacket(kPostgresParse, postgresParseTestBody("_pg3_1", "SELECT id FROM contacts"))...)
		req = append(req, postgresBindExecute("_pg3_1")...)
		response := append(postgresTestPacket('1', nil), postgresExecutedResponse()...)

		span, err := handlePostgresBuffers(t, newPostgresTestContext(), req, response)

		require.NoError(t, err)
		assert.Equal(t, "SELECT", span.Method)
		assert.Equal(t, "contacts", span.Path)
		assert.Equal(t, "SELECT id FROM contacts", span.Statement)
	})
}

func TestHandlePostgresExecuteOfKnownPreparedStatement(t *testing.T) {
	t.Run("keeps the statement text", func(t *testing.T) {
		ctx := newPostgresTestContext()
		preparePostgresStatement(t, ctx, "_pg3_0", "SELECT id FROM contacts WHERE id = $1")

		span, err := handlePostgresBuffers(t, ctx, postgresBindExecute("_pg3_0"), postgresExecutedResponse())

		require.NoError(t, err)
		assert.Equal(t, "SELECT", span.Method)
		assert.Equal(t, "contacts", span.Path)
		assert.Equal(t, "SELECT id FROM contacts WHERE id = $1", span.Statement)
	})

	t.Run("is named again after a re-prepare", func(t *testing.T) {
		ctx := newPostgresTestContext()

		span, err := handlePostgresBuffers(t, ctx, postgresBindExecute("_pg3_0"), postgresExecutedResponse())
		require.NoError(t, err)
		assert.Equal(t, "EXECUTE", span.Method)

		preparePostgresStatement(t, ctx, "_pg3_0", "UPDATE contacts SET name = $1")

		span, err = handlePostgresBuffers(t, ctx, postgresBindExecute("_pg3_0"), postgresExecutedResponse())
		require.NoError(t, err)
		assert.Equal(t, "UPDATE", span.Method)
		assert.Equal(t, "contacts", span.Path)
	})
}

// postgresBindWithParam is a Bind of statement to the unnamed portal with one text parameter.
func postgresBindWithParam(statement string, param []byte) []byte {
	body := append([]byte("\x00"+statement+"\x00"), 0, 0) // portal, statement, no parameter formats
	body = binary.BigEndian.AppendUint16(body, 1)
	body = binary.BigEndian.AppendUint32(body, uint32(len(param)))
	body = append(body, param...)
	body = append(body, 0, 0) // no result formats
	return postgresTestPacket('B', body)
}

func TestHandlePostgresTruncatedBind(t *testing.T) {
	// A Bind with large parameters (a JSON document) fills the 256 captured bytes, so its Execute is not visible.
	bigBind := append(postgresBindWithParam("_pg3_0", []byte(strings.Repeat("j", 600))), postgresTestPacket('E', make([]byte, 5))...)
	bigBind = bigBind[:256]
	// The reply of an INSERT ... RETURNING: BindComplete, then a RowDescription and DataRow cut by the 128 captured bytes.
	cutReply := append(postgresTestPacket('2', nil), postgresTestPacket('T', make([]byte, 200))...)
	cutReply = cutReply[:128]

	t.Run("unknown statement is reported as EXECUTE", func(t *testing.T) {
		span, err := handlePostgresBuffers(t, newPostgresTestContext(), bigBind, cutReply)

		require.NoError(t, err)
		assert.Equal(t, request.EventTypeSQLClient, span.Type)
		assert.Equal(t, "EXECUTE", span.Method)
		assert.Empty(t, span.Statement)
	})

	t.Run("known statement keeps its text", func(t *testing.T) {
		ctx := newPostgresTestContext()
		preparePostgresStatement(t, ctx, "_pg3_0", "INSERT INTO orders (details) VALUES ($1) RETURNING created_at")

		span, err := handlePostgresBuffers(t, ctx, bigBind, cutReply)

		require.NoError(t, err)
		assert.Equal(t, "INSERT", span.Method)
		assert.Equal(t, "orders", span.Path)
		assert.Equal(t, "EXECUTE", span.SQLCommand)
	})

	t.Run("statement parsed earlier in the same request", func(t *testing.T) {
		query := "INSERT INTO orders (details) VALUES ($1) RETURNING created_at"
		req := append(postgresTestPacket(kPostgresParse, postgresParseTestBody("", query)),
			postgresBindWithParam("", []byte(strings.Repeat("j", 600)))...)
		req = append(req, postgresTestPacket('E', make([]byte, 5))...)
		reply := append(postgresTestPacket('1', nil), cutReply...)

		span, err := handlePostgresBuffers(t, newPostgresTestContext(), req[:256], reply[:128])

		require.NoError(t, err)
		assert.Equal(t, "INSERT", span.Method)
		assert.Equal(t, "orders", span.Path)
		assert.Equal(t, query, span.Statement)
	})

	t.Run("a refused Bind is reported with the error of the reply", func(t *testing.T) {
		span, err := handlePostgresBuffers(t, newPostgresTestContext(), bigBind, postgresErrorResponse("08P01", "bind message has 2 parameter formats"))

		require.NoError(t, err)
		assert.Equal(t, "EXECUTE", span.Method)
		assert.Equal(t, 1, span.Status)
		assert.Equal(t, &request.SQLError{SQLState: "08P01", Message: "bind message has 2 parameter formats"}, span.SQLError)
	})

	t.Run("left to the generic matcher when the reply shows nothing", func(t *testing.T) {
		_, err := handlePostgresBuffers(t, newPostgresTestContext(), bigBind, postgresTestPacket('N', make([]byte, 20)))

		require.ErrorIs(t, err, errFallback)
	})
}

func TestHandlePostgresLongSimpleQuery(t *testing.T) {
	// psycopg2 sends a simple Query with the parameters inlined; an ORM query of many columns or a long IN list
	// is often longer than 3000 bytes, past the size the generic matcher accepts.
	long := func(query string) []byte {
		return postgresTestPacket(kPostgresQuery, append([]byte(query+" /*"+strings.Repeat("x", 4000)+"*/"), 0))[:256]
	}
	reply := postgresTestPacket('T', make([]byte, 300))[:128]

	t.Run("SELECT with its table in the capture", func(t *testing.T) {
		span, err := handlePostgresBuffers(t, newPostgresTestContext(), long("SELECT id, name FROM contacts WHERE id IN (1, 2, 3)"), reply)

		require.NoError(t, err)
		assert.Equal(t, "SELECT", span.Method)
		assert.Equal(t, "contacts", span.Path)
		assert.Equal(t, "QUERY", span.SQLCommand)
	})

	t.Run("SELECT whose table is past the capture", func(t *testing.T) {
		columns := strings.Repeat("contacts.some_long_column_name, ", 12)
		span, err := handlePostgresBuffers(t, newPostgresTestContext(), long("SELECT "+columns+"contacts.id FROM contacts"), reply)

		require.NoError(t, err)
		assert.Equal(t, "SELECT", span.Method)
	})
}

func TestHandlePostgresMidStreamFragment(t *testing.T) {
	// A request that starts in the middle of a message and happens to begin with 'Q': the four bytes after it are
	// text, which reads as a length of more than a gigabyte, above anything PostgreSQL accepts.
	fragment := []byte("Quantity, price FROM orders; UPDATE orders SET price = 1 WHERE id = 2" + strings.Repeat(" x", 120))
	reply := postgresTestPacket('T', make([]byte, 300))[:128]

	_, err := handlePostgresBuffers(t, newPostgresTestContext(), fragment[:256], reply)

	require.ErrorIs(t, err, errFallback)
}
