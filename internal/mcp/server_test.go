package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AbrahamCete/reec-cli/internal/reec"
)

func mcpJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return b
}

func startMockMCPServer(t *testing.T, delay time.Duration, hitCounter *atomic.Int32) *httptest.Server {
	t.Helper()
	ident := make([]any, 52)
	ident[0] = 28244
	ident[3] = "2023-508832-68-00"
	ident[5] = "MCP Study \u202eTitle\u0085"
	ident[39] = 777
	info := make([]any, 30)
	info[0] = 28244
	info[1] = "MCP Study Title"
	sponsor := make([]any, 12)
	sponsor[0] = 28244
	sponsor[1] = "MCP Sponsor"
	fixtures := map[string][]byte{
		"getDetailIdentifiacionByIdEstudio": mcpJSON(t, ident),
		"getDetailInformacionByIdEstudio":   mcpJSON(t, info),
		"getDetailOrganismoByIdEstudio":     mcpJSON(t, sponsor),
		"getDetailMedicamentosIdEstudio":    []byte(`[]`),
		"getDetailFasesByIdEstudio":         []byte("reec.fase.uno"),
		"getDetailCentroByIdEstudio":        []byte(`[]`),
		"getDetailCeimByIdEstudio":          []byte(`[]`),
	}

	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hitCounter != nil {
			hitCounter.Add(1)
		}
		if delay > 0 {
			select {
			case <-time.After(delay):
			case <-r.Context().Done():
				return
			}
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/reec/buscador/count":
			_, _ = io.WriteString(w, "12202")

		case r.Method == http.MethodGet && r.URL.Path == "/reec/arise/search":
			q := r.URL.Query().Get("q")
			if q == "fail" {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			payload := map[string]any{
				"processing_time_seconds": 0.25,
				"query":                   map[string]string{"true": "corrected ", "false": ""}[r.URL.Query().Get("correct_query")] + q,
				"total_results":           1,
				"trials": []map[string]any{
					{"euct": "2014-000001-01", "id": 1, "title": "Trial \u0085\u009b \u202eTitle", "indication": "Indication", "relevance": "alta", "rank": 1},
				},
			}
			_, _ = w.Write(mcpJSON(t, payload))

		case r.Method == http.MethodGet && r.URL.Path == "/reec/estudio/2020-000001-00":
			http.Redirect(w, r, "/reec/public/web.html", http.StatusFound)

		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/reec/estudio/"):
			http.SetCookie(w, &http.Cookie{Name: "JSESSIONID", Value: "mcp-sess", Path: "/", HttpOnly: true})
			http.Redirect(w, r, "/reec/public/detail.html", http.StatusFound)

		case r.Method == http.MethodGet && r.URL.Path == "/reec/public/detail.html":
			_, _ = io.WriteString(w, "<html>shell</html>")

		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/reec/detalle/"):
			if c, err := r.Cookie("JSESSIONID"); err != nil || c.Value != "mcp-sess" {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			ep := strings.TrimPrefix(r.URL.Path, "/reec/detalle/")
			body, ok := fixtures[ep]
			if !ok {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write(body)

		case r.Method == http.MethodPost && r.URL.Path == "/reec/buscador/getCCAA":
			_, _ = io.WriteString(w, `[[1,"ANDALUCIA"]]`)

		case r.Method == http.MethodPost && r.URL.Path == "/reec/buscador/getAreasTerapeuticas":
			_, _ = io.WriteString(w, `[["999999000474","Area one"]]`)

		case r.Method == http.MethodPost && r.URL.Path == "/reec/buscador/getCodigosATC":
			_, _ = io.WriteString(w, `[["A01AA01","FLUORURO DE SODIO"]]`)

		case r.Method == http.MethodPost && r.URL.Path == "/reec/buscador/getHospitales":
			_, _ = io.WriteString(w, `[["h1","Hospital One",280796]]`)

		default:
			http.NotFound(w, r)
		}
	}))
}

func runBatch(t *testing.T, client *reec.Client, lines []string) ([]map[string]any, string, error) {
	t.Helper()
	var in bytes.Buffer
	for _, l := range lines {
		in.WriteString(l)
		in.WriteByte('\n')
	}
	var out bytes.Buffer
	err := ServeStdio(context.Background(), client, "0.1.0", &in, &out)
	rawOut := out.String()
	var parsed []map[string]any
	sc := bufio.NewScanner(strings.NewReader(rawOut))
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var m map[string]any
		if uerr := json.Unmarshal([]byte(line), &m); uerr != nil {
			t.Fatalf("invalid JSON response line %q: %v", line, uerr)
		}
		parsed = append(parsed, m)
	}
	return parsed, rawOut, err
}

func toolResultText(t *testing.T, r map[string]any) string {
	t.Helper()
	res, ok := r["result"].(map[string]any)
	if !ok {
		t.Fatalf("response has no result: %v", r)
	}
	content := res["content"].([]any)
	if len(content) != 1 {
		t.Fatalf("unexpected content length: %v", content)
	}
	return content[0].(map[string]any)["text"].(string)
}

func TestMCPThreePhaseHandshakeAndAllFourTools(t *testing.T) {
	var hits atomic.Int32
	srv := startMockMCPServer(t, 0, &hits)
	defer srv.Close()
	client := reec.NewClient(reec.WithBaseURL(srv.URL), reec.WithRetryDelay(0))

	lines := []string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":2,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"1.0"}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":4,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"reec_count","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"reec_search_trials","arguments":{"query":"melanoma","limit":5}}}`,
		`{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"reec_get_study","arguments":{"euct":"2023-508832-68-00"}}}`,
		`{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"reec_list_filters","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"name":"reec_get_study","arguments":{"euct":"abc"}}}`,
	}

	resps, rawOut, err := runBatch(t, client, lines)
	if err != nil {
		t.Fatalf("ServeStdio returned error: %v", err)
	}
	if len(resps) != 10 {
		t.Fatalf("expected 10 responses, got %d: %s", len(resps), rawOut)
	}
	byID := make(map[int]map[string]any, len(resps))
	for _, r := range resps {
		if f, ok := r["id"].(float64); ok {
			byID[int(f)] = r
		}
	}

	if byID[1]["error"] == nil {
		t.Fatalf("id 1 (tools/list before initialize) must error: %v", byID[1])
	}
	if byID[2]["result"] == nil {
		t.Fatalf("id 2 (initialize) must succeed: %v", byID[2])
	}
	initRes := byID[2]["result"].(map[string]any)
	if initRes["serverInfo"].(map[string]any)["name"] != "reec-cli" {
		t.Fatalf("unexpected serverInfo: %v", initRes)
	}
	if byID[3]["error"] == nil {
		t.Fatalf("id 3 (tools/list before notifications/initialized) must error: %v", byID[3])
	}
	if byID[4]["error"] == nil {
		t.Fatalf("id 4 (duplicate initialize) must error: %v", byID[4])
	}

	listRes := byID[5]["result"].(map[string]any)
	tools := listRes["tools"].([]any)
	if len(tools) != 4 {
		t.Fatalf("expected 4 tools, got %d", len(tools))
	}
	names := map[string]bool{}
	for _, rawTool := range tools {
		td := rawTool.(map[string]any)
		name := td["name"].(string)
		names[name] = true
		ann := td["annotations"].(map[string]any)
		readOnly, hasRO := ann["readOnlyHint"]
		destructive, hasD := ann["destructiveHint"]
		idempotent, hasI := ann["idempotentHint"]
		openWorld, hasOW := ann["openWorldHint"]
		if !hasRO || !hasD || !hasI || !hasOW || readOnly != true || destructive != false || idempotent != true || openWorld != true {
			t.Fatalf("tool %v annotations must be 4 explicit booleans: %v", name, ann)
		}
		schema := td["inputSchema"].(map[string]any)
		if schema["additionalProperties"] != false {
			t.Fatalf("tool %v missing additionalProperties:false", name)
		}
	}
	for _, want := range []string{"reec_count", "reec_search_trials", "reec_get_study", "reec_list_filters"} {
		if !names[want] {
			t.Fatalf("missing tool %s", want)
		}
	}

	for id := 6; id <= 9; id++ {
		res, ok := byID[id]["result"].(map[string]any)
		if !ok || res["isError"] == true {
			t.Fatalf("tool call id=%d failed: %v", id, byID[id])
		}
	}
	var countRes reec.CountResult
	if err := json.Unmarshal([]byte(toolResultText(t, byID[6])), &countRes); err != nil || countRes.Count != 12202 {
		t.Fatalf("count tool result: %v %s", err, toolResultText(t, byID[6]))
	}
	var searchRes reec.SearchResult
	if err := json.Unmarshal([]byte(toolResultText(t, byID[7])), &searchRes); err != nil || searchRes.TotalResults != 1 || len(searchRes.Trials) != 1 {
		t.Fatalf("search tool result: %v %s", err, toolResultText(t, byID[7]))
	}
	var studyRes reec.StudyResult
	if err := json.Unmarshal([]byte(toolResultText(t, byID[8])), &studyRes); err != nil || studyRes.ID == nil || *studyRes.ID != 777 {
		t.Fatalf("study tool result: %v %s", err, toolResultText(t, byID[8]))
	}
	var filtersRes reec.FiltersResult
	if err := json.Unmarshal([]byte(toolResultText(t, byID[9])), &filtersRes); err != nil || len(filtersRes.CCAA) != 1 || len(filtersRes.Hospitals) != 1 {
		t.Fatalf("filters tool result: %v %s", err, toolResultText(t, byID[9]))
	}

	// Raw U+202E and C1 controls must never appear unescaped on the wire.
	if strings.ContainsRune(rawOut, '\u202e') || strings.ContainsRune(rawOut, '\u0085') || strings.ContainsRune(rawOut, '\u009b') {
		t.Fatalf("raw BiDi/C1 rune leaked on MCP wire")
	}
	if !strings.Contains(rawOut, `\u202e`) || !strings.Contains(rawOut, `\u0085`) {
		t.Fatalf("expected escaped BiDi/C1 runes on MCP wire")
	}

	errToolRes := byID[10]["result"].(map[string]any)
	if errToolRes["isError"] != true {
		t.Fatalf("expected isError:true for invalid euct, got %v", byID[10])
	}
}

func TestMCPWholeFrameValidationAndSecurity(t *testing.T) {
	var hits atomic.Int32
	srv := startMockMCPServer(t, 0, &hits)
	defer srv.Close()
	client := reec.NewClient(reec.WithBaseURL(srv.URL), reec.WithRetryDelay(0))

	deepNested := strings.Repeat(`{"a":`, 65) + `1` + strings.Repeat(`}`, 65)
	longID := `"` + strings.Repeat("x", maxEncodedRequestIDBytes+10) + `"`

	lines := []string{
		`{"jsonrpc":"2.0","id":1,"method":"ping","params":{"_meta":{"x":"\uD800"}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"ping","params":{"_meta":` + deepNested + `}}`,
		`{"jsonrpc":"2.0","id":3,"method":"ping","params":{"_meta":{"a":1,"a":2}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"ping","result":{}}`,
		`{"jsonrpc":"2.0","id":5,"method":"ping","arguments":{}}`,
		`{"jsonrpc":"2.0","id":` + longID + `,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":1.5,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":"ok","method":"ping"}`,
	}

	resps, _, err := runBatch(t, client, lines)
	if err != nil {
		t.Fatalf("ServeStdio failed: %v", err)
	}
	if len(resps) != 8 {
		t.Fatalf("expected 8 responses, got %d", len(resps))
	}
	for i := 0; i < 7; i++ {
		if resps[i]["error"] == nil {
			t.Fatalf("case %d should have errored, got %v", i, resps[i])
		}
		if resps[i]["id"] != nil {
			t.Fatalf("case %d should return id:null, got %v", i, resps[i]["id"])
		}
	}
	if resps[7]["id"] != "ok" || resps[7]["result"] == nil {
		t.Fatalf("final valid ping failed: %v", resps[7])
	}
	if hits.Load() != 0 {
		t.Fatalf("expected 0 upstream hits during invalid frame tests, got %d", hits.Load())
	}
}

func TestMCPActiveIDCollisionCancellationTimeoutAndEOFDrain(t *testing.T) {
	t.Run("active ID collision returns id:null -32600 and client cancel suppresses reply", func(t *testing.T) {
		srv := startMockMCPServer(t, 400*time.Millisecond, nil)
		defer srv.Close()
		client := reec.NewClient(reec.WithBaseURL(srv.URL), reec.WithRetryDelay(0))

		pr, pw := io.Pipe()
		var outBuf bytes.Buffer
		var outMu sync.Mutex
		sw := &lockedWriter{mu: &outMu, w: &outBuf}

		done := make(chan error, 1)
		go func() {
			done <- serveStdio(context.Background(), client, "0.1.0", pr, sw, serveOptions{
				toolTimeout:     5 * time.Second,
				eofDrainTimeout: 2 * time.Second,
			})
		}()

		writeLine := func(s string) {
			_, _ = io.WriteString(pw, s+"\n")
		}
		writeLine(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`)
		writeLine(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
		time.Sleep(30 * time.Millisecond)
		writeLine(`{"jsonrpc":"2.0","id":"req-1","method":"tools/call","params":{"name":"reec_search_trials","arguments":{"query":"melanoma"}}}`)
		time.Sleep(40 * time.Millisecond)
		writeLine(`{"jsonrpc":"2.0","id":"req-1","method":"ping"}`)
		time.Sleep(40 * time.Millisecond)
		writeLine(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":"req-1"}}`)
		time.Sleep(40 * time.Millisecond)
		_ = pw.Close()

		if err := <-done; err != nil {
			t.Fatalf("serveStdio error: %v", err)
		}

		outMu.Lock()
		raw := outBuf.String()
		outMu.Unlock()

		if !strings.Contains(raw, "duplicate in-flight request id") {
			t.Fatalf("expected duplicate in-flight request id error, got:\n%s", raw)
		}
		if strings.Contains(raw, `"id":"req-1"`) {
			t.Fatalf("canceled request req-1 must not emit a response, got:\n%s", raw)
		}
	})

	t.Run("deadline timeout emits structured timeout reply", func(t *testing.T) {
		srv := startMockMCPServer(t, 400*time.Millisecond, nil)
		defer srv.Close()
		client := reec.NewClient(reec.WithBaseURL(srv.URL), reec.WithRetryDelay(0))

		in := strings.Join([]string{
			`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`,
			`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
			`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"reec_search_trials","arguments":{"query":"melanoma"}}}`,
		}, "\n") + "\n"
		var out bytes.Buffer
		err := serveStdio(context.Background(), client, "0.1.0", strings.NewReader(in), &out, serveOptions{
			toolTimeout:     80 * time.Millisecond,
			eofDrainTimeout: 2 * time.Second,
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !strings.Contains(out.String(), `\"code\":\"timeout\"`) {
			t.Fatalf("expected structured timeout reply, got:\n%s", out.String())
		}
	})

	t.Run("bounded EOF drain returns error on undelivered accepted tool call", func(t *testing.T) {
		srv := startMockMCPServer(t, 800*time.Millisecond, nil)
		defer srv.Close()
		client := reec.NewClient(reec.WithBaseURL(srv.URL), reec.WithRetryDelay(0))

		in := strings.Join([]string{
			`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`,
			`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
			`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"reec_search_trials","arguments":{"query":"melanoma"}}}`,
		}, "\n") + "\n"
		var out bytes.Buffer
		err := serveStdio(context.Background(), client, "0.1.0", strings.NewReader(in), &out, serveOptions{
			toolTimeout:     5 * time.Second,
			eofDrainTimeout: 80 * time.Millisecond,
		})
		if err == nil || !strings.Contains(err.Error(), "EOF drain timed out") {
			t.Fatalf("expected EOF drain timeout error on undelivered tool call, got %v", err)
		}
	})
}

func TestMCPQueueCapsNoEmptyQueueBypassAndLargeValidIngress(t *testing.T) {
	t.Run("outbound byte budget rejects frame larger than queue cap without empty-queue bypass", func(t *testing.T) {
		budget := newByteQueueBudget(256)
		done := make(chan struct{})
		if err := budget.acquire(context.Background(), done, nil, 300); err == nil {
			t.Fatal("expected error when frame exceeds empty queue budget (no empty-queue bypass)")
		}
	})

	t.Run("1 MiB ingress queue handles >1 MiB valid frame via synchronous direct handoff without deadlock", func(t *testing.T) {
		q := newIngressQueue(1 << 20)
		bigLine := bytes.Repeat([]byte("a"), (1<<20)+1024)
		pushed := make(chan bool, 1)
		go func() {
			pushed <- q.push(context.Background(), readEvent{line: bigLine})
			q.closeWriter()
		}()
		ev, ok, canceled := q.pop(context.Background())
		if !ok || canceled || len(ev.line) != len(bigLine) {
			t.Fatalf("unexpected pop result: ok=%v canceled=%v len=%d", ok, canceled, len(ev.line))
		}
		if !<-pushed {
			t.Fatal("expected push to succeed")
		}
	})
}

type lockedWriter struct {
	mu *sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

func TestMCPValidationBoundaries(t *testing.T) {
	nested := func(n int) string {
		return strings.Repeat(`{"a":`, n) + "1" + strings.Repeat("}", n)
	}
	lineDepth64 := `{"jsonrpc":"2.0","id":1,"method":"ping","params":{"_meta":` + nested(62) + `}}`
	lineDepth65 := `{"jsonrpc":"2.0","id":2,"method":"ping","params":{"_meta":` + nested(63) + `}}`

	var hits atomic.Int32
	srv := startMockMCPServer(t, 0, &hits)
	defer srv.Close()
	client := reec.NewClient(reec.WithBaseURL(srv.URL), reec.WithRetryDelay(0))

	resps, _, err := runBatch(t, client, []string{lineDepth64, lineDepth65})
	if err != nil {
		t.Fatalf("ServeStdio failed: %v", err)
	}
	if len(resps) != 2 {
		t.Fatalf("expected 2 responses, got %d", len(resps))
	}
	if resps[0]["result"] == nil || resps[0]["error"] != nil {
		t.Fatalf("depth-64 frame must be accepted, got %v", resps[0])
	}
	if resps[1]["error"] == nil || resps[1]["id"] != nil {
		t.Fatalf("depth-65 frame must be rejected with id:null, got %v", resps[1])
	}
	errObj := resps[1]["error"].(map[string]any)
	if !strings.Contains(errObj["message"].(string), "JSON nesting depth exceeded") {
		t.Fatalf("unexpected depth-65 error: %v", errObj)
	}

	if err := validateJSONFrame([]byte(`{"a":1,"\u0061":2}`)); err == nil || !strings.Contains(err.Error(), "duplicate key") {
		t.Fatalf("escaped duplicate key must be rejected, got %v", err)
	}
	if err := validateJSONFrame([]byte(`{"s":"\uD83D\uDE00"}`)); err != nil {
		t.Fatalf("valid surrogate pair must be accepted, got %v", err)
	}
	var sb strings.Builder
	sb.WriteByte('{')
	for i := 0; i < 260; i++ {
		if i > 0 {
			sb.WriteByte(',')
		}
		sb.WriteString(`"k`)
		sb.WriteString(strconv.Itoa(i))
		sb.WriteString(`":1`)
	}
	sb.WriteByte('}')
	if err := validateJSONFrame([]byte(sb.String())); err == nil || !strings.Contains(err.Error(), "key count limit exceeded") {
		t.Fatalf("260-key object must be rejected, got %v", err)
	}
	if hits.Load() != 0 {
		t.Fatalf("expected 0 upstream hits, got %d", hits.Load())
	}
}

func TestMCPWireIDAndFrameBoundaries(t *testing.T) {
	srv := startMockMCPServer(t, 0, nil)
	defer srv.Close()
	client := reec.NewClient(reec.WithBaseURL(srv.URL), reec.WithRetryDelay(0))

	t.Run("wire ID 1024 bytes accepted and 1025 bytes rejected", func(t *testing.T) {
		okID := strings.Repeat("x", 1022)
		badID := strings.Repeat("x", 1023)
		lines := []string{
			`{"jsonrpc":"2.0","id":"` + okID + `","method":"ping"}`,
			`{"jsonrpc":"2.0","id":"` + badID + `","method":"ping"}`,
		}
		resps, _, err := runBatch(t, client, lines)
		if err != nil {
			t.Fatalf("ServeStdio failed: %v", err)
		}
		if len(resps) != 2 {
			t.Fatalf("expected 2 responses, got %d", len(resps))
		}
		if resps[0]["result"] == nil || resps[0]["id"] != okID {
			t.Fatalf("1024-byte wire ID must be accepted, got id=%v error=%v", resps[0]["id"], resps[0]["error"])
		}
		if resps[1]["error"] == nil || resps[1]["id"] != nil {
			t.Fatalf("1025-byte wire ID must be rejected with id:null, got %v", resps[1])
		}
		if msg := resps[1]["error"].(map[string]any)["message"].(string); !strings.Contains(msg, "id exceeds 1024-byte wire limit") {
			t.Fatalf("unexpected ID-limit error: %q", msg)
		}
	})

	t.Run("exact 2 MiB frame accepted and 2 MiB+1 rejected", func(t *testing.T) {
		base := `{"jsonrpc":"2.0","id":1,"method":"ping"}`
		exact := base + strings.Repeat(" ", maxFrameBytes-len(base))
		if len(exact) != maxFrameBytes {
			t.Fatalf("test setup: len=%d want %d", len(exact), maxFrameBytes)
		}
		var out bytes.Buffer
		err := ServeStdio(context.Background(), client, "0.1.0", strings.NewReader(exact+"\n"), &out)
		if err != nil {
			t.Fatalf("exact 2 MiB frame ServeStdio failed: %v", err)
		}
		var resp map[string]any
		if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &resp); err != nil {
			t.Fatalf("invalid response JSON for exact frame: %v (%q)", err, out.String())
		}
		if resp["result"] == nil || resp["error"] != nil {
			t.Fatalf("exact 2 MiB frame must be accepted, got %v", resp)
		}

		over := exact + " "
		out.Reset()
		err = ServeStdio(context.Background(), client, "0.1.0", strings.NewReader(over+"\n"), &out)
		if err != nil {
			t.Fatalf("over-limit frame ServeStdio failed: %v", err)
		}
		resp = nil
		if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &resp); err != nil {
			t.Fatalf("invalid response JSON for over-limit frame: %v (%q)", err, out.String())
		}
		if resp["error"] == nil || resp["id"] != nil {
			t.Fatalf("2 MiB+1 frame must be rejected with id:null, got %v", resp)
		}
		if msg := resp["error"].(map[string]any)["message"].(string); !strings.Contains(msg, "frame exceeds") {
			t.Fatalf("unexpected frame-limit error: %q", msg)
		}
	})
}

func TestMCPFrameCapSymmetricExcludingNewline(t *testing.T) {
	if maxFrameBytes != maxResponseFrameBytes {
		t.Fatalf("inbound cap %d != outbound cap %d", maxFrameBytes, maxResponseFrameBytes)
	}
	base, err := encodeResponsePayload(rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("1"), Result: ""}, maxResponseFrameBytes)
	if err != nil {
		t.Fatalf("base encode failed: %v", err)
	}
	if len(base) == 0 || base[len(base)-1] != '\n' {
		t.Fatalf("encoded frame must end with newline")
	}
	baseContent := len(base) - 1
	pad := maxResponseFrameBytes - baseContent
	if pad <= 0 {
		t.Fatalf("unexpected base content length %d", baseContent)
	}
	exact := rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("1"), Result: strings.Repeat("a", pad)}
	payload, err := encodeResponsePayload(exact, maxResponseFrameBytes)
	if err != nil {
		t.Fatalf("exact-limit outbound frame rejected: %v", err)
	}
	if len(payload) != maxResponseFrameBytes+1 {
		t.Fatalf("encoded payload len = %d, want %d", len(payload), maxResponseFrameBytes+1)
	}
	if payload[len(payload)-1] != '\n' {
		t.Fatal("payload does not end with newline")
	}
	over := rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("1"), Result: strings.Repeat("a", pad+1)}
	if _, err := encodeResponsePayload(over, maxResponseFrameBytes); !errors.Is(err, errFrameTooLarge) {
		t.Fatalf("expected errFrameTooLarge for over-limit frame, got %v", err)
	}
}

type blockingIDWriter struct {
	mu      sync.Mutex
	buf     bytes.Buffer
	blockOn string
	blocked chan struct{}
	release chan struct{}
}

func (w *blockingIDWriter) Write(p []byte) (int, error) {
	if strings.Contains(string(p), w.blockOn) {
		select {
		case <-w.blocked:
		default:
			close(w.blocked)
		}
		<-w.release
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}

func TestMCPActiveIDReservedWhileWriterBlocked(t *testing.T) {
	srv := startMockMCPServer(t, 0, nil)
	defer srv.Close()
	client := reec.NewClient(reec.WithBaseURL(srv.URL), reec.WithRetryDelay(0))

	pr, pw := io.Pipe()
	w := &blockingIDWriter{
		blockOn: `"id":"dup"`,
		blocked: make(chan struct{}),
		release: make(chan struct{}),
	}
	done := make(chan error, 1)
	go func() {
		done <- serveStdio(context.Background(), client, "0.1.0", pr, w, serveOptions{
			toolTimeout:     5 * time.Second,
			eofDrainTimeout: 2 * time.Second,
		})
	}()

	writeLine := func(s string) {
		_, _ = io.WriteString(pw, s+"\n")
	}
	writeLine(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`)
	writeLine(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	time.Sleep(30 * time.Millisecond)
	writeLine(`{"jsonrpc":"2.0","id":"dup","method":"ping"}`)
	select {
	case <-w.blocked:
	case <-time.After(2 * time.Second):
		t.Fatal("writer never reached blocked Write for first dup response")
	}
	writeLine(`{"jsonrpc":"2.0","id":"dup","method":"ping"}`)
	time.Sleep(80 * time.Millisecond)
	close(w.release)
	_ = pw.Close()

	if err := <-done; err != nil {
		t.Fatalf("serveStdio error: %v", err)
	}

	w.mu.Lock()
	raw := w.buf.String()
	w.mu.Unlock()

	var parsed []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(raw), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("invalid output line %q: %v", line, err)
		}
		parsed = append(parsed, m)
	}
	dupOK := 0
	dupRejected := 0
	for _, m := range parsed {
		if m["id"] == "dup" && m["result"] != nil {
			dupOK++
		}
		if m["id"] == nil && m["error"] != nil {
			if msg, _ := m["error"].(map[string]any)["message"].(string); strings.Contains(msg, "duplicate in-flight request id") {
				dupRejected++
			}
		}
	}
	if dupOK != 1 || dupRejected != 1 {
		t.Fatalf("expected 1 accepted + 1 duplicate-rejected ping, got ok=%d rejected=%d raw=%s", dupOK, dupRejected, raw)
	}
}

func TestMCPPreIOValidationZeroUpstreamHits(t *testing.T) {
	var hits atomic.Int32
	srv := startMockMCPServer(t, 0, &hits)
	defer srv.Close()
	client := reec.NewClient(reec.WithBaseURL(srv.URL), reec.WithRetryDelay(0))

	lines := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"reec_search_trials","arguments":{"limit":0}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"reec_search_trials","arguments":{"query":"---"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"reec_get_study","arguments":{"euct":"abc"}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"reec_search_trials","arguments":{"query":"melanoma","bogus":"1"}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"reec_count","arguments":{"x":1}}}`,
		`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"reec_list_filters","arguments":{"x":1}}}`,
		`{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"reec_list_filters","arguments":{"catalog":"bogus"}}}`,
		`{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"reec_list_filters","arguments":{"catalog":""}}}`,
		`{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"name":"reec_search_trials","arguments":{"query":"melanoma","correct_query":"true"}}}`,
	}
	resps, _, err := runBatch(t, client, lines)
	if err != nil {
		t.Fatalf("ServeStdio failed: %v", err)
	}
	if len(resps) != 10 {
		t.Fatalf("expected 10 responses, got %d", len(resps))
	}
	for i := 1; i < len(resps); i++ {
		res, ok := resps[i]["result"].(map[string]any)
		if !ok || res["isError"] != true {
			t.Fatalf("response %d must be isError:true validation envelope, got %v", i, resps[i])
		}
	}
	if hits.Load() != 0 {
		t.Fatalf("pre-I/O validation must make 0 upstream hits, got %d", hits.Load())
	}
}

func TestMCPSmallFrameFallback(t *testing.T) {
	srv := startMockMCPServer(t, 0, nil)
	defer srv.Close()
	client := reec.NewClient(reec.WithBaseURL(srv.URL), reec.WithRetryDelay(0))

	in := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"reec_search_trials","arguments":{"query":"melanoma"}}}`,
	}, "\n") + "\n"
	var out bytes.Buffer
	err := serveStdio(context.Background(), client, "0.1.0", strings.NewReader(in), &out, serveOptions{
		maxResponseFrame: 512,
		toolTimeout:      5 * time.Second,
		eofDrainTimeout:  2 * time.Second,
	})
	if err != nil {
		t.Fatalf("small-frame fallback must not fail serveStdio: %v", err)
	}
	raw := strings.TrimSpace(out.String())
	lines := strings.Split(raw, "\n")
	if len(lines) < 3 {
		t.Fatalf("expected at least 3 response lines, got %d: %q", len(lines), raw)
	}
	for _, line := range lines {
		if len(line) > 512 {
			t.Fatalf("response line exceeds 512-byte small frame cap: len=%d", len(line))
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("invalid JSON line under small frame: %v (%q)", err, line)
		}
	}
	if !strings.Contains(raw, "response exceeded 512-byte frame limit") {
		t.Fatalf("expected tools/list frame-limit error fallback, got: %q", raw)
	}
	if !strings.Contains(raw, "response_too_large") {
		t.Fatalf("expected tool call response_too_large fallback, got: %q", raw)
	}
}

func TestMCPC1AndBiDiWireEscaping(t *testing.T) {
	srv := startMockMCPServer(t, 0, nil)
	defer srv.Close()
	client := reec.NewClient(reec.WithBaseURL(srv.URL), reec.WithRetryDelay(0))

	lines := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"reec_search_trials","arguments":{"query":"melanoma"}}}`,
	}
	resps, rawOut, err := runBatch(t, client, lines)
	if err != nil {
		t.Fatalf("ServeStdio failed: %v", err)
	}
	if len(resps) != 2 || resps[1]["result"] == nil {
		t.Fatalf("expected successful tool response, got %d responses: %v", len(resps), resps)
	}
	if strings.ContainsRune(rawOut, '\u0085') || strings.ContainsRune(rawOut, '\u009b') || strings.ContainsRune(rawOut, '\u202e') {
		t.Fatalf("raw C1/BiDi control leaked on MCP wire")
	}
	for _, want := range []string{`\u0085`, `\u009b`, `\u202e`} {
		if !strings.Contains(rawOut, want) {
			t.Fatalf("expected escaped %s on MCP wire", want)
		}
	}
}

func TestMCPOptionalToolArguments(t *testing.T) {
	srv := startMockMCPServer(t, 0, nil)
	defer srv.Close()
	client := reec.NewClient(reec.WithBaseURL(srv.URL), reec.WithRetryDelay(0))
	resps, _, err := runBatch(t, client, []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"reec_search_trials","arguments":{"query":"melanoma"}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"reec_search_trials","arguments":{"query":"melanoma","correct_query":true}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"reec_list_filters","arguments":{"catalog":"codigos_atc"}}}`,
	})
	if err != nil || len(resps) != 4 {
		t.Fatalf("responses=%d err=%v", len(resps), err)
	}
	payload := map[int]map[string]any{}
	for _, r := range resps {
		id := int(r["id"].(float64))
		if id == 1 {
			continue
		}
		var out map[string]any
		if err := json.Unmarshal([]byte(toolResultText(t, r)), &out); err != nil {
			t.Fatal(err)
		}
		payload[id] = out
	}
	if p := payload[2]; p["correct_query"] != false || p["query_corrected"] != false || p["executed_query"] != "melanoma" {
		t.Errorf("default search = %v", p)
	}
	if p := payload[3]; p["correct_query"] != true || p["query_corrected"] != true || p["query"] != "melanoma" || p["executed_query"] != "corrected melanoma" {
		t.Errorf("corrected search = %v", p)
	}
	_, hasATC := payload[4]["codigos_atc"]
	_, hasHospitals := payload[4]["hospitales"]
	if !hasATC || hasHospitals {
		t.Errorf("single catalog = %v", payload[4])
	}
}

func TestMCPToolErrorsNotFoundAndUpstream(t *testing.T) {
	srv := startMockMCPServer(t, 0, nil)
	defer srv.Close()
	client := reec.NewClient(reec.WithBaseURL(srv.URL), reec.WithRetryDelay(0))

	lines := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"reec_get_study","arguments":{"euct":"2020-000001-00"}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"reec_search_trials","arguments":{"query":"fail"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"unknown_tool","arguments":{}}}`,
	}
	resps, _, err := runBatch(t, client, lines)
	if err != nil {
		t.Fatalf("ServeStdio failed: %v", err)
	}
	if len(resps) != 4 {
		t.Fatalf("expected 4 responses, got %d", len(resps))
	}
	byID := map[int]map[string]any{}
	for _, r := range resps {
		if f, ok := r["id"].(float64); ok {
			byID[int(f)] = r
		}
	}
	nf := byID[2]["result"].(map[string]any)
	if nf["isError"] != true || !strings.Contains(toolResultText(t, byID[2]), `"code":"not_found"`) {
		t.Fatalf("expected not_found tool error, got %v", byID[2])
	}
	up := byID[3]["result"].(map[string]any)
	if up["isError"] != true || !strings.Contains(toolResultText(t, byID[3]), `"status_code":500`) {
		t.Fatalf("expected upstream_error with status 500, got %v", byID[3])
	}
	if byID[4]["error"] == nil {
		t.Fatalf("unknown tool must return JSON-RPC error, got %v", byID[4])
	}
}

type gateBody struct {
	gate     <-chan struct{}
	data     []byte
	readDone chan struct{}
	once     *sync.Once
}

func (b *gateBody) Read(p []byte) (int, error) {
	<-b.gate
	if len(b.data) == 0 {
		b.once.Do(func() { close(b.readDone) })
		return 0, io.EOF
	}
	n := copy(p, b.data)
	b.data = b.data[n:]
	return n, nil
}

func (b *gateBody) Close() error { return nil }

type gateTransport struct {
	gate     <-chan struct{}
	payload  []byte
	readDone chan struct{}
	once     *sync.Once
}

func (rt *gateTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       &gateBody{gate: rt.gate, data: rt.payload, readDone: rt.readDone, once: rt.once},
		Request:    req,
	}, nil
}

func TestMCPLateToolCompletionAfterShutdownDoesNotPanic(t *testing.T) {
	for iter := 0; iter < 8; iter++ {
		gate := make(chan struct{})
		readDone := make(chan struct{})
		payload := []byte(`{"processing_time_seconds":0,"query":"melanoma","total_results":0,"trials":[]}`)
		tr := &gateTransport{gate: gate, payload: payload, readDone: readDone, once: &sync.Once{}}
		client := reec.NewClient(
			reec.WithBaseURL("http://127.0.0.1:1"),
			reec.WithHTTPClient(&http.Client{Transport: tr}),
			reec.WithRetryDelay(0),
		)

		input := strings.Join([]string{
			`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`,
			`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
			`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"reec_search_trials","arguments":{"query":"melanoma"}}}`,
		}, "\n") + "\n"

		var stdout bytes.Buffer
		opts := defaultServeOptions()
		opts.eofDrainTimeout = 30 * time.Millisecond
		opts.writeShutdownTimeout = 30 * time.Millisecond
		opts.toolTimeout = 2 * time.Second

		done := make(chan error, 1)
		go func() {
			done <- serveStdio(context.Background(), client, "0.1.0", strings.NewReader(input), &stdout, opts)
		}()

		var err error
		select {
		case err = <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("serveStdio did not return within bounded shutdown window")
		}
		if err == nil {
			t.Fatalf("iteration %d: expected non-nil shutdown error for undelivered tool call", iter)
		}

		close(gate)
		select {
		case <-readDone:
		case <-time.After(2 * time.Second):
			t.Fatal("stalled body was never read to completion")
		}
		time.Sleep(20 * time.Millisecond)
	}
}
