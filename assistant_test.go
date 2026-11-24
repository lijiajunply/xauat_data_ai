package main

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

func fixedTime() time.Time {
	return time.Date(2026, time.November, 24, 9, 0, 0, 0, beijing)
}

func TestSelectExam(t *testing.T) {
	morning := exam{Name: "数学", Time: "2026-11-24（周二） 10:00～11:30", Location: "A101"}
	afternoon := exam{Name: "英语", Time: "2026-11-24 14:00-16:00", Location: "B202"}
	started := exam{Name: "物理", Time: "2026-11-24 09:00~11:00", Location: "C303"}
	past := exam{Time: "2026-11-23 08:00-10:00"}
	tests := []struct {
		name  string
		items []exam
		want  *exam
		bad   bool
	}{
		{name: "empty"},
		{name: "sort_by_start_in_beijing", items: []exam{afternoon, past, morning, started}, want: &morning},
		{name: "already_started_at_exact_boundary", items: []exam{started, past}},
		{name: "invalid_row_could_be_earlier", items: []exam{morning, {Time: "待定"}}, bad: true},
		{name: "invalid_calendar_date", items: []exam{{Time: "2026-02-30 10:00-11:00"}}, bad: true},
		{name: "invalid_clock", items: []exam{{Time: "2026-11-24 25:00-26:00"}}, bad: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := selectExam(tt.items, fixedTime().UTC())
			if !reflect.DeepEqual(got, tt.want) || (err != nil) != tt.bad {
				t.Fatalf("selectExam = %#v, %v; want %#v, bad = %v", got, err, tt.want, tt.bad)
			}
		})
	}
}

func TestArticleURL(t *testing.T) {
	path := "生活/校园 卡"
	if !validArticlePath(path) {
		t.Fatal("valid article path rejected")
	}
	const want = "https://baike.xauat.site/zh/wiki/%E7%94%9F%E6%B4%BB/%E6%A0%A1%E5%9B%AD%20%E5%8D%A1"
	if got := articleURL(defaultWikiOrigin, path); got != want {
		t.Fatalf("articleURL = %s, want %s", got, want)
	}
	for _, path := range []string{"/外部", "https://outside.example", "../other", "%2e%2e/other", "tag/other", "path?x=y", "\n", "a//b"} {
		if validArticlePath(path) {
			t.Errorf("unsafe path accepted: %q", path)
		}
	}
}

func TestLiveExamIsDisabledByDefault(t *testing.T) {
	env := map[string]string{
		"APP_MODE": "live", "WIKI_MCP_TOKEN": "wiki-key", "MODEL_API_KEY": "model-key",
		"MODEL_NAME": "test-model", "MODEL_BASE_URL": "https://model.example/v1",
	}
	get := func(key string) string { return env[key] }
	cfg, err := loadConfig(get)
	if err != nil || cfg.sample || len(cfg.examModes) != 0 {
		t.Fatalf("unexpected live defaults, err = %v", err)
	}
	env["EXAM_VERIFIED_LOGIN_MODES"] = "0"
	if _, err := loadConfig(get); err == nil {
		t.Fatal("exam enabled without TLS")
	}
	env["TLS_CERT_FILE"], env["TLS_KEY_FILE"] = "cert.pem", "key.pem"
	cfg, err = loadConfig(get)
	if err != nil || !cfg.examModes["0"] || cfg.examModes["1"] {
		t.Fatalf("unexpected enabled modes, err = %v", err)
	}
	env["MODEL_BASE_URL"] = "http://model.example/v1"
	if _, err := loadConfig(get); err == nil {
		t.Fatal("accepted cleartext model URL")
	}
}

func TestCleanInput(t *testing.T) {
	got := cleanInput("校园卡 Cookie: SID=demo-session; 学号 ２０２６１２３４ Authorization: Bearer model-key STUDENT_ID=20261234", []string{"demo-session", "model-key"})
	if !strings.Contains(got, "校园卡") || strings.ContainsAny(got, "ID２") || strings.Contains(got, "secret") || strings.Contains(got, "model-key") {
		t.Fatalf("unexpected sanitized input %q", got)
	}
}

func TestConfigRejectsInvalidSettings(t *testing.T) {
	for _, tc := range []struct {
		key, value string
	}{
		{"LISTEN_ADDR", "missing-port"},
		{"TLS_CERT_FILE", "unpaired.pem"},
		{"CHAT_TIMEOUT", "1h"},
		{"CHAT_MAX_CONCURRENT", "0"},
		{"APP_MODE", "invalid"},
	} {
		t.Run(tc.key, func(t *testing.T) {
			_, err := loadConfig(func(key string) string {
				if key == tc.key {
					return tc.value
				}
				return ""
			})
			if err == nil || !strings.Contains(err.Error(), tc.key) {
				t.Fatalf("expected a configuration error for %s, got %v", tc.key, err)
			}
		})
	}
}
