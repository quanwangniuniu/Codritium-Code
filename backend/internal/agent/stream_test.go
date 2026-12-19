package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"codritium/backend/internal/auth"
	"codritium/backend/internal/events"
	"codritium/backend/internal/llm"
	"codritium/backend/internal/platform/testutil"
)

// COD-118: a client that lost its event stream, or reads it slowly, gets
// everything it has not applied yet.

type streamFixture struct {
	t       *testing.T
	handler Handler
	server  *httptest.Server
	store   *events.Store
	text    *llm.TextBroadcaster
	sid     uuid.UUID
}

func newStreamFixture(t *testing.T) *streamFixture {
	t.Helper()
	pool := testutil.Pool(t)
	user := testutil.NewUser(t, pool, "user")
	f := &streamFixture{
		t:     t,
		store: events.NewStore(pool),
		text:  llm.NewTextBroadcaster(),
		sid:   testutil.NewSession(t, pool, user, "01-broken-discount-calculator", "easy"),
	}
	f.handler = Handler{Pool: pool, Events: f.store, Text: f.text}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/sessions/{id}/stream", func(w http.ResponseWriter, r *http.Request) {
		f.handler.sessionStream(w, r.WithContext(auth.WithUser(r.Context(), user)))
	})
	f.server = httptest.NewServer(mux)
	t.Cleanup(f.server.Close)
	return f
}

func (f *streamFixture) append(ev events.Event) int64 {
	f.t.Helper()
	env, err := f.store.Append(context.Background(), f.sid, ev)
	if err != nil {
		f.t.Fatalf("append: %v", err)
	}
	return env.Seq
}

// connection is one SSE client.
type connection struct {
	t     *testing.T
	lines *bufio.Reader
	close func()
}

func (f *streamFixture) get(query string) (*http.Response, func()) {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet,
		f.server.URL+"/api/sessions/"+f.sid.String()+"/stream"+query, nil)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		cancel()
		f.t.Fatalf("connect: %v", err)
	}
	return res, func() { cancel(); _ = res.Body.Close() }
}

func (f *streamFixture) connect(query string) *connection {
	f.t.Helper()
	res, done := f.get(query)
	f.t.Cleanup(done)
	if res.StatusCode != http.StatusOK {
		f.t.Fatalf("connect %q = %d", query, res.StatusCode)
	}
	return &connection{t: f.t, lines: bufio.NewReader(res.Body), close: done}
}

type sseMessage struct {
	event string
	data  struct {
		Seq       int64          `json:"seq"`
		Kind      string         `json:"kind"`
		Payload   map[string]any `json:"payload"`
		TurnIndex int            `json:"turn_index"`
		Text      string         `json:"text"`
		Start     bool           `json:"start"`
	}
}

// next reads one message. It waits at most as long as the request may take.
func (c *connection) next() sseMessage {
	c.t.Helper()
	var m sseMessage
	for {
		line, err := c.lines.ReadString('\n')
		if err != nil {
			c.t.Fatalf("stream ended: %v", err)
		}
		line = strings.TrimSuffix(line, "\n")
		switch {
		case strings.HasPrefix(line, "event: "):
			m.event = line[len("event: "):]
		case strings.HasPrefix(line, "data: "):
			if err := json.Unmarshal([]byte(line[len("data: "):]), &m.data); err != nil {
				c.t.Fatalf("data %q: %v", line, err)
			}
		case line == "":
			return m
		}
	}
}

func (c *connection) wantReady(seq int64) {
	c.t.Helper()
	if m := c.next(); m.event != "ready" || m.data.Seq != seq {
		c.t.Fatalf("first message = %s %+v, want ready at %d", m.event, m.data, seq)
	}
}

func (c *connection) wantEvents(seqs ...int64) {
	c.t.Helper()
	for _, seq := range seqs {
		if m := c.next(); m.event != "agent_event" || m.data.Seq != seq {
			c.t.Fatalf("got %s %+v, want event %d", m.event, m.data, seq)
		}
	}
}

func (c *connection) wantText(turn int, text string, start bool) {
	c.t.Helper()
	m := c.next()
	if m.event != "message" || m.data.TurnIndex != turn || m.data.Text != text || m.data.Start != start {
		c.t.Fatalf("got %s %+v, want text %q of turn %d (start %v)", m.event, m.data, text, turn, start)
	}
}

func after(seq int64) string { return "?after=" + strconv.FormatInt(seq, 10) }

func TestSessionStream_ContinuesAfterTheLastSeqReceived(t *testing.T) {
	f := newStreamFixture(t)
	c := f.connect("")
	c.wantReady(0)
	first := f.append(events.TurnInterrupted{TurnIndex: 1})
	c.wantEvents(first)
	c.close()

	// Two events nobody is there for.
	missed := []int64{f.append(events.DecisionTimedOut{ToolUseID: "tu-1"}), f.append(events.TurnCompleted{TurnIndex: 1})}

	c = f.connect(after(first))
	c.wantReady(first)
	c.wantEvents(missed...)
	c.wantEvents(f.append(events.TurnCompleted{TurnIndex: 2})) // and then live
}

func TestSessionStream_WithoutASeqStartsFromNow(t *testing.T) {
	f := newStreamFixture(t)
	f.append(events.TurnCompleted{TurnIndex: 1})
	last := f.append(events.TurnCompleted{TurnIndex: 2})

	c := f.connect("")
	c.wantReady(last)
	c.wantEvents(f.append(events.TurnCompleted{TurnIndex: 3}))
}

func TestSessionStream_RefusesABadSeq(t *testing.T) {
	f := newStreamFixture(t)
	for _, query := range []string{"?after=x", "?after=-1", "?after=1.5", "?after=99999999999999999999"} {
		res, done := f.get(query)
		done()
		if res.StatusCode != http.StatusBadRequest {
			t.Errorf("%s = %d, want 400", query, res.StatusCode)
		}
	}
}

// The client stops reading while far more is written than any buffer holds.
// Writing must not wait for it, and it must find everything afterwards.
func TestSessionStream_SlowClientMissesNothing(t *testing.T) {
	f := newStreamFixture(t)
	c := f.connect("")
	c.wantReady(0)

	const n = 2*streamBatch + 50
	content := strings.Repeat("x = 1\n", 10_000)
	began := time.Now()
	for i := range n {
		f.text.Publish(f.sid, 1, strconv.Itoa(i)+" ")
		f.append(events.ToolResult{ToolUseID: strconv.Itoa(i), AfterContent: &content})
	}
	if took := time.Since(began); took > 15*time.Second {
		t.Fatalf("writing took %s: it waited for the client", took)
	}

	var text, want strings.Builder
	next := 0
	for next < n {
		m := c.next()
		if m.event == "message" {
			text.WriteString(m.data.Text)
			continue
		}
		if got := m.data.Payload["tool_use_id"]; got != strconv.Itoa(next) {
			t.Fatalf("event %v arrived, want %d", got, next)
		}
		next++
	}
	for i := range n {
		want.WriteString(strconv.Itoa(i) + " ")
	}
	if text.String() != want.String() {
		t.Fatalf("reply text arrived as %.200q…", text.String())
	}
}

// onQuery runs a function right before each query of a pool.
type onQuery func(sql string)

func (f onQuery) TraceQueryStart(ctx context.Context, _ *pgx.Conn, q pgx.TraceQueryStartData) context.Context {
	f(q.SQL)
	return ctx
}

func (onQuery) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// A client closes the reply on turn_completed, so no text may come after it.
// Here the model finishes at the worst moment: just as the stream goes to read
// the events, which then include the end of the turn.
func TestSessionStream_ReplyArrivesBeforeItsTurnEnds(t *testing.T) {
	f := newStreamFixture(t)
	ended := false
	cfg := f.handler.Pool.Config()
	cfg.ConnConfig.Tracer = onQuery(func(sql string) {
		if !strings.Contains(sql, "seq > $2") || ended {
			return
		}
		ended = true
		f.text.Publish(f.sid, 1, "last words")
		f.append(events.TurnCompleted{TurnIndex: 1})
	})
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	f.handler.Events = events.NewStore(pool) // reads here, writes with f.store

	c := f.connect(after(0))
	c.wantReady(0)
	c.wantText(1, "last words", true)
	if m := c.next(); m.data.Kind != "turn_completed" {
		t.Fatalf("got %s %+v, want the end of the turn", m.event, m.data)
	}
}

func TestSessionStream_ReconnectingGetsTheWholeReply(t *testing.T) {
	f := newStreamFixture(t)
	c := f.connect("")
	c.wantReady(0)
	f.text.Publish(f.sid, 1, "one ")
	c.wantText(1, "one ", true)
	c.close()

	f.text.Publish(f.sid, 1, "two ")

	c = f.connect(after(0))
	c.wantReady(0)
	c.wantText(1, "one two ", true)
	f.text.Publish(f.sid, 1, "three")
	c.wantText(1, "three", false)
	ended := f.append(events.TurnCompleted{TurnIndex: 1})
	c.wantEvents(ended)
	c.close()

	// Also when the turn ended meanwhile.
	c = f.connect(after(ended - 1))
	c.wantReady(ended - 1)
	c.wantText(1, "one two three", true)
	c.wantEvents(ended)
}
