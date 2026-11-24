package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func sampleServer() *chatServer {
	sample := sampleData{now: fixedTime}
	return &chatServer{
		assistant: &assistant{model: sample, exams: sample, wiki: sample, now: fixedTime, wikiBase: "http://127.0.0.1:8080"},
		sample:    true, timeout: time.Second, inFlight: make(chan struct{}, 2),
	}
}

func newChatRequest(ctx context.Context, base, message, topic, session string) *http.Request {
	var input chatInput
	input.Message = message
	input.Context.WikiTopic = topic
	body, _ := json.Marshal(input)
	r, _ := http.NewRequestWithContext(ctx, http.MethodPost, base+"/v1/chat", bytes.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	if session != "" {
		r.Header.Set(sessionHeader, session)
	}
	return r
}

func checkEvents(t *testing.T, body, code, componentType string) {
	t.Helper()
	want := []string{"event: text"}
	if componentType != "" {
		want = append(want, "event: component")
		if !strings.Contains(body, fmt.Sprintf("\"version\":1,\"type\":%q", componentType)) {
			t.Fatalf("missing component %s:\n%s", componentType, body)
		}
	}
	want = append(want, "event: done")
	var received []string
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(line, "event: ") {
			received = append(received, line)
		}
		if data, ok := strings.CutPrefix(line, "data: "); ok && !json.Valid([]byte(data)) {
			t.Fatalf("invalid event JSON %q", data)
		}
	}
	if !reflect.DeepEqual(received, want) || !strings.Contains(body, fmt.Sprintf("\"code\":%q", code)) {
		t.Fatalf("unexpected events:\n%s", body)
	}
}

func TestSampleChat(t *testing.T) {
	router := sampleServer().routes()
	tests := []struct {
		message, topic, session, code, component, text string
	}{
		{"我下一场考试是什么时候", "", "sample-session", "ok", "exam_card", "高等数学"},
		{"校园卡丢了怎么补办", "", "", "ok", "wiki_source_card", "http://127.0.0.1:8080/zh/wiki/"},
		{"需要去哪里呢", "校园卡", "", "ok", "wiki_source_card", "样例服务窗口"},
		{"我下一场考试是什么时候", "", "sample-expired", "login_required", "", "重新登录"},
		{"我下一场考试是什么时候", "", "", "login_required", "", "重新登录"},
		{"我下一场考试是什么时候", "", "sample-empty", "no_upcoming_exam", "", "没有尚未开始"},
		{"我下一场考试是什么时候", "", "sample-error", "exam_unavailable", "", "暂时无法"},
		{"校园停车怎么办理", "", "", "wiki_not_found", "", "暂未找到"},
		{"帮我写诗", "", "", "unsupported", "", "校园办事资料"},
	}
	for _, tc := range tests {
		t.Run(tc.message+"/"+tc.session, func(t *testing.T) {
			req := newChatRequest(context.Background(), "", tc.message, tc.topic, tc.session)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK || !rec.Flushed || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/event-stream") {
				t.Fatalf("unexpected response %d, %v", rec.Code, rec.Header())
			}
			checkEvents(t, rec.Body.String(), tc.code, tc.component)
			if !strings.Contains(rec.Body.String(), tc.text) {
				t.Fatalf("missing %q in %s", tc.text, rec.Body)
			}
		})
	}
}

func TestChatValidation(t *testing.T) {
	router := sampleServer().routes()
	tests := []struct {
		body, contentType, code string
		status                  int
	}{
		{"{}", "text/plain", "unsupported_media_type", 415},
		{"{}", "application/json", "invalid_request", 400},
		{`{"message":"abc","student_id":"20261234"}`, "application/json", "invalid_request", 400},
		{`{"message":"abc"} {}`, "application/json", "invalid_request", 400},
		{`{"message":"abc"}` + strings.Repeat(" ", maxRequestBody), "application/json", "request_too_large", 413},
	}
	for _, tc := range tests {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat", strings.NewReader(tc.body))
		req.Header.Set("Content-Type", tc.contentType)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != tc.status || !strings.Contains(rec.Body.String(), tc.code) ||
			!strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json") {
			t.Fatalf("unexpected validation response: %d %s", rec.Code, rec.Body)
		}
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"status":"ok"}` {
		t.Fatalf("healthz: %d %s", rec.Code, rec.Body)
	}
}

func TestLiveAdaptersThroughChat(t *testing.T) {
	const (
		modelKey    = "model-secret"
		wikiKey     = "wiki-secret"
		luminousKey = "luminous-secret"
		studentID   = "20261234"
		cookieA     = "JSESSIONID=alpha-secret; SID=interior-secret"
		cookieB     = "JSESSIONID=bravo-secret"
	)
	secrets := []string{modelKey, wikiKey, luminousKey, studentID, "alpha-secret", "interior-secret", "bravo-secret"}
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	var toolCalls atomic.Int32
	lumMCP := mcp.NewServer(&mcp.Implementation{Name: "test-luminous", Version: "1"}, nil)
	lumMCP.AddTool(&mcp.Tool{Name: "get_exam_arrangements", InputSchema: map[string]any{"type": "object"}}, func(_ context.Context, request *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		toolCalls.Add(1)
		var args map[string]string
		if json.Unmarshal(request.Params.Arguments, &args) != nil || len(args) != 2 || args["school_code"] != "XAUAT" {
			t.Error("unexpected Luminous tool arguments")
		}
		var name, location string
		switch args["cookie"] {
		case cookieA:
			name, location = "学生 A 的数学", "A101"
		case cookieB:
			name, location = "学生 B 的英语", "B202"
		case "expired":
			return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: "上游返回 HTTP 401"}}}, nil
		case "empty":
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "[]"}}}, nil
		default:
			return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: "unexpected: " + cookieA}}}, nil
		}
		return &mcp.CallToolResult{
			Content: []mcp.Content{},
			StructuredContent: []map[string]string{{
				"name": name, "location": location, "time": "2026-11-24 10:00-11:00", "studentId": studentID, "seat": "32",
			}},
		}, nil
	})
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return lumMCP },
		&mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
	lum := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/mcp" || r.Header.Get("Authorization") != "Bearer "+luminousKey ||
			r.Header.Get(sessionHeader) != "" || r.Header.Get("Cookie") != "" {
			t.Error("unexpected Luminous HTTP request")
		}
		handler.ServeHTTP(w, r)
	}))
	defer lum.Close()

	verifyRequest := func(r *http.Request, key, path string) string {
		t.Helper()
		body, err := io.ReadAll(r.Body)
		if err != nil || r.Method != http.MethodPost || r.URL.Path != path ||
			r.Header.Get("Authorization") != "Bearer "+key || r.Header.Get("Cookie") != "" || r.Header.Get(sessionHeader) != "" {
			t.Error("unexpected upstream HTTP request")
		}
		for _, secret := range secrets {
			if strings.Contains(string(body), secret) {
				t.Error("unexpected credential in upstream body")
			}
		}
		return string(body)
	}
	var wikiCalls atomic.Int32
	wiki := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		wikiCalls.Add(1)
		body := verifyRequest(r, wikiKey, "/api/mcp")
		var rpc struct {
			ID     int `json:"id"`
			Method string
			Params struct {
				Name      string
				Arguments map[string]any
			}
		}
		if json.Unmarshal([]byte(body), &rpc) != nil || rpc.Method != "tools/call" {
			t.Error("invalid wiki JSON-RPC envelope")
		}
		var result any
		switch rpc.Params.Name {
		case "search_wiki":
			want := map[string]any{"query": "校园卡", "page": float64(1), "pageSize": float64(3)}
			if !reflect.DeepEqual(rpc.Params.Arguments, want) {
				t.Error("wiki search received unexpected arguments")
			}
			result = map[string]any{"_raw": map[string]any{"articles": []map[string]string{
				{"path": "生活/校园卡"}, {"path": "已撤回"}, {"path": "另一个主题"}, {"path": "第四条"},
			}}}
		case "get_article":
			path, _ := rpc.Params.Arguments["path"].(string)
			var articlePayload any
			switch path {
			case "生活/校园卡":
				articlePayload = article{Path: path, Title: "校园卡办事指南", Markdown: "挂失后到服务窗口补办。\n学号：" + studentID}
			case "已撤回":
				articlePayload = nil
			case "另一个主题":
				articlePayload = article{Path: path, Title: "图书借阅", Markdown: "可在图书馆借阅。"}
			default:
				t.Error("attempted to read more than the top three results")
			}
			raw, _ := json.Marshal(map[string]any{"article": articlePayload})
			result = map[string]any{"content": []map[string]string{{"type": "text", "text": string(raw)}}}
		default:
			t.Error("unexpected wiki tool")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": rpc.ID, "result": result})
	}))
	defer wiki.Close()

	var modelCalls atomic.Int32
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		modelCalls.Add(1)
		body := verifyRequest(r, modelKey, "/v1/chat/completions")
		if strings.Contains(body, "学生 A 的数学") || strings.Contains(body, "学生 B 的英语") ||
			strings.Contains(body, "\"tools\"") || !strings.Contains(body, "\"model\":\"test-model\"") {
			t.Error("unexpected model request")
		}
		var request struct {
			Messages []struct {
				Role    string
				Content string
			}
		}
		if json.Unmarshal([]byte(body), &request) != nil || len(request.Messages) != 2 || request.Messages[1].Role != "user" {
			t.Error("invalid model message shape")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		input := request.Messages[1].Content
		var out any
		switch {
		case strings.Contains(input, "模型故障"):
			http.Error(w, modelKey, http.StatusBadGateway)
			return
		case strings.Contains(input, "articles_in_order"):
			if !strings.Contains(input, "挂失后到服务窗口补办") || strings.Contains(input, "第四条") {
				t.Error("model did not receive expected published article text")
			}
			if strings.Contains(input, "来源错误测试") {
				out = wikiAnswer{Source: 9, Summary: "来源不存在"}
			} else {
				out = wikiAnswer{Source: 1, Summary: "挂失后到服务窗口补办。"}
			}
		case strings.Contains(input, "考试"):
			out = classification{Intent: "next_exam"}
		default:
			out = classification{Intent: "wiki", Query: "校园卡"}
		}
		raw, _ := json.Marshal(out)
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{
			map[string]any{"finish_reason": "stop", "message": map[string]string{"content": string(raw)}},
		}})
	}))
	defer model.Close()

	s := &chatServer{
		assistant: &assistant{
			model: &openAIModel{endpoint: model.URL + "/v1/chat/completions", name: "test-model", http: upstreamHTTP(modelKey, time.Second)},
			exams: &luminousClient{endpoint: lum.URL + "/mcp", http: upstreamHTTP(luminousKey, time.Second), logger: logger},
			wiki:  &luckyWikiClient{endpoint: wiki.URL + "/api/mcp", http: upstreamHTTP(wikiKey, time.Second), logger: logger},
			now:   fixedTime, wikiBase: defaultWikiOrigin, secrets: []string{modelKey, wikiKey, luminousKey},
		},
		examModes: map[string]bool{"0": true}, timeout: 3 * time.Second, inFlight: make(chan struct{}, 2),
	}
	server := httptest.NewTLSServer(s.routes())
	defer server.Close()

	call := func(message, session, mode, code, card string) string {
		t.Helper()
		r := newChatRequest(context.Background(), server.URL, message, "", session)
		if mode != "" {
			r.Header.Set(loginModeHeader, mode)
		}
		response, err := server.Client().Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		if err != nil || response.StatusCode != http.StatusOK {
			t.Fatalf("chat HTTP %d: %v", response.StatusCode, err)
		}
		checkEvents(t, string(body), code, card)
		for _, secret := range secrets {
			if strings.Contains(string(body), secret) {
				t.Fatal("credential exposed in response")
			}
		}
		return string(body)
	}

	a := call("考试 "+studentID+" "+cookieA, cookieA, "0", "ok", "exam_card")
	b := call("下一场考试", cookieB, "0", "ok", "exam_card")
	if !strings.Contains(a, "A101") || strings.Contains(a, "B202") || !strings.Contains(b, "B202") || strings.Contains(b, "A101") {
		t.Error("fixture sessions returned incorrect personal data")
	}
	call("考试", cookieA, "1", "exam_disabled", "")
	call("考试", cookieA, "", "exam_disabled", "")
	call("考试", "", "0", "login_required", "")
	call("考试", "", "", "login_required", "")
	call("考试", "expired", "0", "login_required", "")
	call("考试", "empty", "0", "no_upcoming_exam", "")
	call("考试", "failure", "0", "exam_unavailable", "")
	if got := toolCalls.Load(); got != 5 {
		t.Errorf("unexpected Luminous tool call count %d", got)
	}
	answer := call("校园卡怎么补办，学号 "+studentID+"，SID=interior-secret "+modelKey, cookieA, "", "ok", "wiki_source_card")
	if !strings.Contains(answer, articleURL(defaultWikiOrigin, "生活/校园卡")) {
		t.Fatal("response omitted source URL")
	}
	call("校园卡来源错误测试", "", "", "wiki_unavailable", "")
	call("模型故障", "", "", "model_unavailable", "")
	if wikiCalls.Load() != 8 || modelCalls.Load() != 14 {
		t.Errorf("unexpected upstream call count: wiki %d, model %d", wikiCalls.Load(), modelCalls.Load())
	}

	req := newChatRequest(context.Background(), "", "考试", "", cookieA)
	req.Header.Set(loginModeHeader, "0")
	rec := httptest.NewRecorder()
	s.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "secure_transport_required") {
		t.Fatal("accepted live cookie over cleartext")
	}
	for _, secret := range secrets {
		if strings.Contains(logs.String(), secret) {
			t.Fatal("credential exposed in logs")
		}
	}
	for _, want := range []string{"search_wiki", "get_article", "get_exam_arrangements", "duration_ms", "upstream_error", "login_required"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("missing %q in tool logs", want)
		}
	}
}

func TestChatTimeoutAndClientCancellationReachUpstream(t *testing.T) {
	for _, cancelClient := range []bool{false, true} {
		t.Run(fmt.Sprintf("client_cancel_%t", cancelClient), func(t *testing.T) {
			started := make(chan struct{})
			upstreamDone := make(chan struct{})
			model := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				close(started)
				<-r.Context().Done()
				close(upstreamDone)
			}))
			defer model.Close()
			s := sampleServer()
			s.assistant.model = &openAIModel{endpoint: model.URL, name: "test-model", http: upstreamHTTP("", time.Second)}
			s.inFlight = make(chan struct{}, 1)
			if !cancelClient {
				s.timeout = 400 * time.Millisecond
			}
			server := httptest.NewServer(s.routes())
			defer server.Close()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			type result struct {
				body string
				err  error
			}
			done := make(chan result, 1)
			go func() {
				req := newChatRequest(ctx, server.URL, "等待上游响应", "", "")
				resp, err := server.Client().Do(req)
				if err != nil {
					done <- result{err: err}
					return
				}
				defer resp.Body.Close()
				body, err := io.ReadAll(resp.Body)
				done <- result{body: string(body), err: err}
			}()
			select {
			case <-started:
			case <-time.After(2 * time.Second):
				t.Fatal("model request did not start")
			}

			if cancelClient {
				req := newChatRequest(context.Background(), server.URL, "并发请求", "", "")
				resp, err := server.Client().Do(req)
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close()
				if resp.StatusCode != http.StatusTooManyRequests || resp.Header.Get("Retry-After") == "" {
					t.Fatalf("concurrency limit response %d", resp.StatusCode)
				}
				cancel()
			}

			select {
			case <-upstreamDone:
			case <-time.After(2 * time.Second):
				t.Fatal("cancellation did not reach model HTTP request")
			}
			select {
			case result := <-done:
				if cancelClient {
					if result.err == nil {
						t.Fatal("aborted client unexpectedly received a response")
					}
				} else {
					if result.err != nil {
						t.Fatal(result.err)
					}
					checkEvents(t, result.body, "timeout", "")
				}
			case <-time.After(2 * time.Second):
				t.Fatal("chat request did not complete")
			}
		})
	}
}

func TestUpstreamHTTPKeepsCredentialsOnConfiguredOrigin(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("credential-bearing request followed a redirect")
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-key" {
			t.Error("authorization missing from configured origin")
		}
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer redirect.Close()

	err := postJSON(context.Background(), upstreamHTTP("test-key", time.Second), redirect.URL, map[string]string{"secret": "test-cookie"}, new(map[string]any))
	if err == nil {
		t.Fatal("redirect accepted as an upstream response")
	}
}

func TestPublishedSSEExamplesMatchService(t *testing.T) {
	router := sampleServer().routes()
	for _, example := range []struct{ file, message, session string }{
		{"examples/next-exam.sse", "我下一场考试是什么时候", "sample-session"},
		{"examples/wiki-source.sse", "校园卡丢了怎么补办", ""},
	} {
		t.Run(example.file, func(t *testing.T) {
			expected, err := os.ReadFile(example.file)
			if err != nil {
				t.Fatal(err)
			}
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, newChatRequest(context.Background(), "", example.message, "", example.session))
			if !bytes.Equal(expected, rec.Body.Bytes()) {
				t.Fatalf("published example differs from current contract:\n%s", rec.Body)
			}
		})
	}
}

func TestSampleModeWiringAndArticle(t *testing.T) {
	cfg, err := loadConfig(func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	s := cfg.server(slog.New(slog.DiscardHandler))
	chat := httptest.NewRecorder()
	s.routes().ServeHTTP(chat, newChatRequest(context.Background(), "", "校园卡怎么补办", "", ""))
	checkEvents(t, chat.Body.String(), "ok", "wiki_source_card")
	for _, tc := range []struct {
		path   string
		status int
	}{
		{"/zh/wiki/联调样例/校园卡", http.StatusOK},
		{"/zh/wiki/无此文章", http.StatusNotFound},
	} {
		page := httptest.NewRecorder()
		serveSampleArticle(page, httptest.NewRequest(http.MethodGet, tc.path, nil))
		if page.Code != tc.status || (tc.status == http.StatusOK && strings.TrimSpace(page.Body.String()) != sampleArticleSummary) {
			t.Fatalf("unexpected article response: %d %s", page.Code, page.Body)
		}
	}
}
