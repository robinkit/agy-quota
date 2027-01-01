package notify

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/agy-quota/agy-quota/internal/guard"
	"github.com/agy-quota/agy-quota/internal/pricing"
	"github.com/agy-quota/agy-quota/internal/scanner"
	"github.com/agy-quota/agy-quota/internal/storage"
	"github.com/agy-quota/agy-quota/internal/version"
)

func TestSharedTokenPollerDeduplication(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": []any{}})
	}))
	defer ts.Close()

	store, err := storage.OpenServerStore(":memory:")
	if err != nil {
		t.Fatalf("OpenServerStore: %v", err)
	}
	defer store.Close()

	cp1, _, _ := store.CreateCarpool("A车", 0)
	cp2, _, _ := store.CreateCarpool("B车", 0)
	shared := "111111:SHAREDTOKEN123456"
	_, _ = store.UpdateTelegramConfig(cp1.ID, storage.TelegramConfig{Enabled: true, BotToken: shared, AdminChatID: "100"})
	_, _ = store.UpdateTelegramConfig(cp2.ID, storage.TelegramConfig{Enabled: true, BotToken: shared, AdminChatID: "200"})

	eng := guard.New(store, guard.DefaultLocation(), nil)
	n := New(store, eng, guard.DefaultLocation())
	n.SetAPIBase(ts.URL)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	n.Start(ctx)
	time.Sleep(50 * time.Millisecond)

	if got := n.ActivePollerCount(); got != 1 {
		t.Fatalf("expected 1 deduplicated poller for shared token, got %d", got)
	}
}

func TestTelegramChatTypeIsolationMutePresetsAndContext(t *testing.T) {
	var mu sync.Mutex
	var sentTexts []string
	var cancelAfterFirstSend context.CancelFunc
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/sendMessage") {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			if s, ok := body["text"].(string); ok {
				sentTexts = append(sentTexts, s)
			}
			c := cancelAfterFirstSend
			cancelAfterFirstSend = nil
			mu.Unlock()
			if c != nil {
				c()
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": []any{}})
	}))
	defer ts.Close()

	store, err := storage.OpenServerStore(":memory:")
	if err != nil {
		t.Fatalf("OpenServerStore: %v", err)
	}
	defer store.Close()

	cp1, _, _ := store.CreateCarpool("家庭车", 0)
	cp2, _, _ := store.CreateCarpool("秘密车", 0)
	_, _, _ = store.CreateMember(cp1.ID, "alice@gmail.com", "Alice", "", "42", storage.RoleAdmin, 1, -1, -1)
	_, _ = store.UpdateTelegramConfig(cp1.ID, storage.TelegramConfig{
		Enabled:            true,
		BotToken:           "222:TOKENXYZ",
		AdminChatID:        "42",
		GroupChatID:        "-10099",
		NotifyWarnTarget:   "admin",
		NotifyDigestTarget: "none",
	})
	_, _ = store.UpdateTelegramConfig(cp2.ID, storage.TelegramConfig{
		Enabled:     true,
		BotToken:    "222:TOKENXYZ",
		AdminChatID: "999",
		GroupChatID: "-20099",
	})

	eng := guard.New(store, guard.DefaultLocation(), nil)
	n := New(store, eng, guard.DefaultLocation())
	n.SetAPIBase(ts.URL)
	eng.SetDispatcher(n)
	ctx := context.Background()

	// P0-2: Alice is bound to cp1, but asking from cp2's group MUST NOT leak cp1's data into cp2's group!
	if reply := n.HandleCommandText(ctx, "222:TOKENXYZ", "-20099", "supergroup", "42", "/status 家庭车"); !strings.Contains(reply, "无权访问") && !strings.Contains(reply, "未在你已授权的车队中找到") {
		t.Fatalf("expected denial when bound user queries cp1 from unrelated group, got: %s", reply)
	}
	// P0-2: Alice asking from an completely unbound group MUST be denied
	if reply := n.HandleCommandText(ctx, "222:TOKENXYZ", "-77777", "group", "42", "/status"); !strings.Contains(reply, "无权访问") {
		t.Fatalf("expected denial from unbound group even for bound member, got: %s", reply)
	}
	// P0-2: Private DM from Alice IS allowed and can write /official (supports both new `c` and legacy `3p`)
	if reply := n.HandleCommandText(ctx, "222:TOKENXYZ", "42", "private", "42", "/official c 5h 72"); !strings.Contains(reply, "72.0%") {
		t.Fatalf("expected private DM /official c to succeed, got: %s", reply)
	}
	if reply := n.HandleCommandText(ctx, "222:TOKENXYZ", "42", "private", "42", "/official 3p 5h 72"); !strings.Contains(reply, "72.0%") {
		t.Fatalf("expected private DM /official 3p to succeed, got: %s", reply)
	}
	// P1-14: /mute strictly enforces preset allowlist
	if reply := n.HandleCommandText(ctx, "222:TOKENXYZ", "-10099", "supergroup", "42", "/mute 45m"); !strings.Contains(reply, "30m / 2h / 24h / off") {
		t.Fatalf("expected non-preset /mute 45m to be rejected, got: %s", reply)
	}
	if reply := n.HandleCommandText(ctx, "222:TOKENXYZ", "-10099", "supergroup", "42", "/mute 2h"); !strings.Contains(reply, "静音") {
		t.Fatalf("expected /mute 2h to succeed, got: %s", reply)
	}

	// P1-11: canceled ctx aborts command write before mutating DB
	canceledCtx, cancelNow := context.WithCancel(context.Background())
	cancelNow()
	if reply := n.HandleCommandText(canceledCtx, "222:TOKENXYZ", "42", "private", "42", "/mute off"); reply != "" {
		t.Fatalf("expected canceled command to abort cleanly, got: %s", reply)
	}

	// P1-11: multi-recipient digest respects mid-delivery cancellation
	_, _ = store.UpdateTelegramConfig(cp1.ID, storage.TelegramConfig{
		Enabled:            true,
		BotToken:           "222:TOKENXYZ",
		AdminChatID:        "42",
		GroupChatID:        "-10099",
		NotifyDigestTarget: "both",
	})
	dCtx, dCancel := context.WithCancel(context.Background())
	mu.Lock()
	sentTexts = nil
	cancelAfterFirstSend = dCancel
	mu.Unlock()
	_ = n.SendDigest(dCtx, cp1.ID, true)
	mu.Lock()
	gotCount := len(sentTexts)
	mu.Unlock()
	if gotCount != 1 {
		t.Fatalf("expected digest to stop after 1st send on cancel, got %d", gotCount)
	}

	// P2-5: redact bot token
	redacted := redactTokenError(errors.New("Post https://api.telegram.org/bot222:TOKENXYZ/sendMessage: dial error"), "222:TOKENXYZ")
	if strings.Contains(redacted.Error(), "TOKENXYZ") {
		t.Fatalf("expected token redacted, got: %s", redacted.Error())
	}
}

func TestTelegramHTMLFormattingFallbackAndEscaping(t *testing.T) {
	// 1. SendMessageContext sends parse_mode=HTML and retries plain text on HTTP 400 "can't parse entities"
	var mu sync.Mutex
	var calls []map[string]any
	attempt := 0
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		calls = append(calls, body)
		attempt++
		cur := attempt
		mu.Unlock()
		if cur == 1 {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"ok":false,"error_code":400,"description":"Bad Request: can't parse entities"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": map[string]any{}})
	}))
	defer ts.Close()

	store, err := storage.OpenServerStore(":memory:")
	if err != nil {
		t.Fatalf("OpenServerStore: %v", err)
	}
	defer store.Close()

	loc := guard.DefaultLocation()
	eng := guard.New(store, loc, nil)
	n := New(store, eng, loc)
	n.SetAPIBase(ts.URL)

	ctx := context.Background()
	if err := n.SendMessageContext(ctx, "333:TOK", "42", "<b>Hello</b> &amp; <code>world</code>"); err != nil {
		t.Fatalf("expected fallback retry to succeed, got: %v", err)
	}
	mu.Lock()
	if len(calls) != 2 {
		mu.Unlock()
		t.Fatalf("expected 2 HTTP calls (HTML + plain fallback), got %d", len(calls))
	}
	if calls[0]["parse_mode"] != "HTML" {
		mu.Unlock()
		t.Fatalf("expected 1st call parse_mode=HTML, got %v", calls[0]["parse_mode"])
	}
	if _, hasPM := calls[1]["parse_mode"]; hasPM {
		mu.Unlock()
		t.Fatalf("expected 2nd call to omit parse_mode, got %v", calls[1]["parse_mode"])
	}
	if got, _ := calls[1]["text"].(string); strings.Contains(got, "<b>") || !strings.Contains(got, "Hello & world") {
		mu.Unlock()
		t.Fatalf("expected stripped plain text on fallback, got %q", got)
	}
	mu.Unlock()

	// 2. formatAlertHTML formats unknown_model with real guard wording into bulleted <code> lines without duplicate instructions
	alert := guard.PendingAlert{
		CarpoolID: 1,
		RuleKey:   "unknown_model:test",
		Severity:  "warn",
		Title:     "[车队<A>&B] 发现未定价模型",
		Message:   "请前往 Web 主控台「模型与定价」补录：gemini-flash-worker-agy, gemini-pro-orchestrator-neon, <script>bad</script>",
	}
	formatted := formatAlertHTML(alert, time.Date(2026, 12, 27, 15, 30, 0, 0, loc))
	if !strings.Contains(formatted, "🧩") || !strings.Contains(formatted, "<blockquote>") {
		t.Fatalf("expected unknown_model icon and blockquote, got:\n%s", formatted)
	}
	if !strings.Contains(formatted, "以下模型暂未配置单价：\n• <code>gemini-flash-worker-agy</code>\n• <code>gemini-pro-orchestrator-neon</code>\n• <code>&lt;script&gt;bad&lt;/script&gt;</code></blockquote>") {
		t.Fatalf("expected neutral header and bulleted code list without trailing blank line, got:\n%s", formatted)
	}
	if strings.Count(formatted, "模型与定价") != 1 {
		t.Fatalf("expected single instruction copy for 模型与定价, got count=%d:\n%s", strings.Count(formatted, "模型与定价"), formatted)
	}
	if !strings.Contains(formatted, "<code>车队&lt;A&gt;&amp;B</code>") {
		t.Fatalf("expected escaped carpool name in meta line, got:\n%s", formatted)
	}
	if strings.Contains(formatted, "<script>") {
		t.Fatalf("raw <script> leaked into HTML alert:\n%s", formatted)
	}

	// 3. FormatDigestTextContext + SendDigest (stores tag-free text in DB) + SendTestMessage + commands
	cp, _, _ := store.CreateCarpool("极光<队>&1", 0)
	_, _, _ = store.CreateMember(cp.ID, "alice@gmail.com", "Alice<X>&Y", "", "77", storage.RoleAdmin, 1, -1, -1)
	_, _ = store.UpdateTelegramConfig(cp.ID, storage.TelegramConfig{
		Enabled:            true,
		BotToken:           "333:TOK",
		AdminChatID:        "77",
		NotifyDigestTarget: "admin",
	})
	_ = store.UpsertQuotaSnapshotContext(ctx, cp.ID, scanner.OfficialQuotaRecord{
		BucketID:          "gemini-weekly",
		RemainingFraction: 0.72,
		ResetTime:         time.Now().UTC().Add(26 * time.Hour).Format(time.RFC3339),
		ObservedAt:        time.Now().UTC().Format(time.RFC3339Nano),
	}, storage.QuotaSourceCLI, 0)

	digestHTML, err := n.FormatDigestTextContext(ctx, cp.ID)
	if err != nil {
		t.Fatalf("FormatDigestTextContext: %v", err)
	}
	for _, want := range []string{"<b>AGY Quota · 每日简报</b>", "<b>极光&lt;队&gt;&amp;1</b>", "72.0%", "▰", "▱", "🥇", "<b>Alice&lt;X&gt;&amp;Y</b>", "后 (", "G $", "C $"} {
		if !strings.Contains(digestHTML, want) {
			t.Fatalf("expected digest HTML to contain %q, got:\n%s", want, digestHTML)
		}
	}
	if strings.Contains(digestHTML, "3P") {
		t.Fatalf("expected digest HTML not to contain 3P, got:\n%s", digestHTML)
	}

	// Reset HTTP server handler to always succeed for SendDigest and SendTestMessage
	tsOK := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		calls = append(calls, body)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": map[string]any{}})
	}))
	defer tsOK.Close()
	n.SetAPIBase(tsOK.URL)

	if err := n.SendDigest(ctx, cp.ID, true); err != nil {
		t.Fatalf("SendDigest manual: %v", err)
	}
	events, err := store.ListAlertEvents(cp.ID, 10)
	if err != nil || len(events) == 0 {
		t.Fatalf("expected alert_events record after SendDigest, err=%v len=%d", err, len(events))
	}
	if strings.Contains(events[0].Message, "<b>") || strings.Contains(events[0].Message, "<blockquote>") {
		t.Fatalf("expected tag-free plain text in alert_events, got:\n%s", events[0].Message)
	}

	mu.Lock()
	calls = nil
	mu.Unlock()
	if err := n.SendTestMessage(ctx, cp.ID); err != nil {
		t.Fatalf("SendTestMessage: %v", err)
	}
	mu.Lock()
	if len(calls) != 1 {
		mu.Unlock()
		t.Fatalf("expected 1 test send, got %d", len(calls))
	}
	testText, _ := calls[0]["text"].(string)
	mu.Unlock()
	if !strings.Contains(testText, "<b>") || !strings.Contains(testText, version.Version) || !strings.Contains(testText, "极光&lt;队&gt;&amp;1") {
		t.Fatalf("expected versioned escaped HTML in test message, got:\n%s", testText)
	}

	// Commands return well-formed escaped HTML
	helpReply := n.HandleCommandText(ctx, "333:TOK", "77", "private", "77", "/help")
	if !strings.Contains(helpReply, "<b>") || !strings.Contains(helpReply, "&lt;g|c&gt;") {
		t.Fatalf("unexpected /help HTML:\n%s", helpReply)
	}
	statusReply := n.HandleCommandText(ctx, "333:TOK", "77", "private", "77", "/status")
	if !strings.Contains(statusReply, "<blockquote>") || !strings.Contains(statusReply, "极光&lt;队&gt;&amp;1") || !strings.Contains(statusReply, "Alice&lt;X&gt;&amp;Y") {
		t.Fatalf("unexpected /status HTML:\n%s", statusReply)
	}
	meReply := n.HandleCommandText(ctx, "333:TOK", "77", "private", "77", "/me")
	if !strings.Contains(meReply, "<blockquote>") || !strings.Contains(meReply, "Alice&lt;X&gt;&amp;Y") {
		t.Fatalf("unexpected /me HTML:\n%s", meReply)
	}
	membersReply := n.HandleCommandText(ctx, "333:TOK", "77", "private", "77", "/members")
	if !strings.Contains(membersReply, "<blockquote>") || !strings.Contains(membersReply, "Alice&lt;X&gt;&amp;Y") {
		t.Fatalf("unexpected /members HTML:\n%s", membersReply)
	}

	// 4. Invalid carpool hint in authorization error must be HTML-escaped at output boundary
	badHintReply := n.HandleCommandText(ctx, "333:TOK", "77", "private", "77", "/status <script>x</script>")
	if !strings.Contains(badHintReply, "&lt;script&gt;x&lt;/script&gt;") || strings.Contains(badHintReply, "<script>") {
		t.Fatalf("expected escaped invalid carpool hint in error reply, got:\n%s", badHintReply)
	}

	// 5. Ambiguity reply across 2 authorized carpools escapes stored HTML-like carpool name
	cpLit, _, _ := store.CreateCarpool("<b>A&B</b>", 0)
	_, _, _ = store.CreateMember(cpLit.ID, "alice@gmail.com", "Alice", "", "77", storage.RoleAdmin, 1, -1, -1)
	_, _ = store.UpdateTelegramConfig(cpLit.ID, storage.TelegramConfig{
		Enabled:            true,
		BotToken:           "333:TOK",
		AdminChatID:        "77",
		NotifyDigestTarget: "admin",
	})
	ambigReply := n.HandleCommandText(ctx, "333:TOK", "77", "private", "77", "/status")
	if !strings.Contains(ambigReply, "&lt;b&gt;A&amp;B&lt;/b&gt;") || strings.Contains(ambigReply, "<b>") {
		t.Fatalf("expected escaped carpool name in ambiguity reply, got:\n%s", ambigReply)
	}

	// 6. SendDigest with literal HTML-like carpool name escapes HTML output and sanitizes DB alert_events
	cpTag, _, _ := store.CreateCarpool("<b>literal</b> & Co", 0)
	_, _ = store.UpdateTelegramConfig(cpTag.ID, storage.TelegramConfig{
		Enabled:            true,
		BotToken:           "444:TAGTOK",
		AdminChatID:        "88",
		NotifyDigestTarget: "admin",
	})
	tagDigest, err := n.FormatDigestTextContext(ctx, cpTag.ID)
	if err != nil {
		t.Fatalf("FormatDigestTextContext tag carpool: %v", err)
	}
	if !strings.Contains(tagDigest, "&lt;b&gt;literal&lt;/b&gt; &amp; Co") {
		t.Fatalf("expected escaped literal HTML carpool name in digest HTML, got:\n%s", tagDigest)
	}
	if err := n.SendDigest(ctx, cpTag.ID, true); err != nil {
		t.Fatalf("SendDigest tag carpool: %v", err)
	}
	tagEvents, err := store.ListAlertEvents(cpTag.ID, 5)
	if err != nil || len(tagEvents) == 0 {
		t.Fatalf("expected alert_events record for tag carpool, err=%v len=%d", err, len(tagEvents))
	}
	for _, forbidden := range []string{"<b>", "</b>", "<blockquote>", "<code>"} {
		if strings.Contains(tagEvents[0].Message, forbidden) {
			t.Fatalf("expected sanitized DB message without %q, got:\n%s", forbidden, tagEvents[0].Message)
		}
	}
	if !strings.Contains(tagEvents[0].Message, "literal & Co") {
		t.Fatalf("expected preserved plain text literal & Co in DB message, got:\n%s", tagEvents[0].Message)
	}

	// 7. Plan name is HTML-escaped in digest and /status
	cpPlan, _, _ := store.CreateCarpool("PlanPool", 0)
	_, _ = store.UpdateCarpoolSettingsWithPlan(cpPlan.ID, "PlanPool", "Ultra <20x> & Family", 0, "", true)
	_, _ = store.UpdateTelegramConfig(cpPlan.ID, storage.TelegramConfig{
		Enabled:     true,
		BotToken:    "555:PLANTOK",
		AdminChatID: "99",
	})
	planDigest, err := n.FormatDigestTextContext(ctx, cpPlan.ID)
	if err != nil {
		t.Fatalf("FormatDigestTextContext plan: %v", err)
	}
	if !strings.Contains(planDigest, "✦ <i>Ultra &lt;20x&gt; &amp; Family</i>") {
		t.Fatalf("expected escaped plan_name in digest, got:\n%s", planDigest)
	}
	statusReply = n.HandleCommandText(ctx, "555:PLANTOK", "99", "private", "99", "/status")
	if !strings.Contains(statusReply, "✦ <i>Ultra &lt;20x&gt; &amp; Family</i>") {
		t.Fatalf("expected escaped plan_name in /status reply, got:\n%s", statusReply)
	}
}

func TestMemberPersonalBindingNotifyCallbacksDigestAndGetMe(t *testing.T) {
	var mu sync.Mutex
	getMeCalls := 0
	var editedTexts []string
	var sentMsgs []struct {
		chatID string
		text   string
	}
	var answered []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/getMe"):
			mu.Lock()
			getMeCalls++
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": map[string]any{"username": "agy_test_bot"}})
		case strings.HasSuffix(r.URL.Path, "/sendMessage"):
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			cid, _ := body["chat_id"].(string)
			txt, _ := body["text"].(string)
			sentMsgs = append(sentMsgs, struct {
				chatID string
				text   string
			}{chatID: cid, text: txt})
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		case strings.HasSuffix(r.URL.Path, "/editMessageText"):
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			txt, _ := body["text"].(string)
			editedTexts = append(editedTexts, txt)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		case strings.HasSuffix(r.URL.Path, "/answerCallbackQuery"):
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			txt, _ := body["text"].(string)
			answered = append(answered, txt)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		}
	}))
	defer ts.Close()

	store, err := storage.OpenServerStore(":memory:")
	if err != nil {
		t.Fatalf("OpenServerStore: %v", err)
	}
	defer store.Close()

	cp, code, _ := store.CreateCarpool("个人推送车队", 5)
	botTok := "777:PERSONALTOK"
	otherTok := "888:OTHERTOK"
	_, _ = store.UpdateTelegramConfig(cp.ID, storage.TelegramConfig{
		Enabled:       true,
		BotToken:      botTok,
		DigestEnabled: false, // Team digest disabled; personal digest must still work!
		DigestHour:    22,
	})
	m1, _, _ := store.CreateMember(cp.ID, "alice@example.com", "AliceSecret", "", "", storage.RoleMember, 1, -1, -1)
	m2, _, _ := store.CreateMember(cp.ID, "bob@example.com", "BobPrivate", "", "", storage.RoleMember, 1, -1, -1)

	eng := guard.New(store, guard.DefaultLocation(), nil)
	n := New(store, eng, guard.DefaultLocation())
	n.SetAPIBase(ts.URL)
	ctx := context.Background()

	// 1. GetBotUsername caching
	u1, err := n.GetBotUsername(ctx, cp.ID)
	if err != nil || u1 != "agy_test_bot" {
		t.Fatalf("GetBotUsername 1: got=%q err=%v", u1, err)
	}
	u2, err := n.GetBotUsername(ctx, cp.ID)
	if err != nil || u2 != "agy_test_bot" {
		t.Fatalf("GetBotUsername 2: got=%q err=%v", u2, err)
	}
	mu.Lock()
	calls := getMeCalls
	mu.Unlock()
	if calls != 1 {
		t.Fatalf("expected 1 cached getMe call, got %d", calls)
	}

	// 2. Group chat rejects /bind /unbind /notify
	if rep := n.HandleCommandText(ctx, botTok, "-1001", "group", "501", "/bind "+code+" alice@example.com"); !strings.Contains(rep, "私聊") {
		t.Fatalf("expected group /bind rejection, got %q", rep)
	}

	// 3. Deep-link /start bind_<token> & cross-bot rejection
	bindTok, _, err := store.CreateTGBindTokenContext(ctx, cp.ID, m1.ID, storage.DefaultTGBindTTL)
	if err != nil {
		t.Fatalf("CreateTGBindTokenContext: %v", err)
	}
	if rep := n.HandleCommandText(ctx, otherTok, "501", "private", "501", "/start bind_"+bindTok); !strings.Contains(rep, "失败") {
		t.Fatalf("expected cross-bot bind rejection, got %q", rep)
	}
	if rep := n.HandleCommandText(ctx, botTok, "501", "private", "501", "/start bind_"+bindTok); !strings.Contains(rep, "绑定成功") {
		t.Fatalf("expected deep-link bind success, got %q", rep)
	}
	if rep := n.HandleCommandText(ctx, botTok, "502", "private", "502", "/bind "+bindTok); !strings.Contains(rep, "失败") {
		t.Fatalf("expected reused token rejection, got %q", rep)
	}

	// 4. Code bind first-claim + anti-hijacking
	if rep := n.HandleCommandText(ctx, botTok, "601", "private", "601", "/bind "+code+" bob@example.com"); !strings.Contains(rep, "绑定成功") {
		t.Fatalf("expected code bind success for m2, got %q", rep)
	}
	if rep := n.HandleCommandText(ctx, botTok, "999", "private", "999", "/bind "+code+" bob@example.com"); !strings.Contains(rep, "失败") {
		t.Fatalf("expected hijack rejection for m2, got %q", rep)
	}

	// 5. Inline callback toggle + spoofing rejection
	cbSpoof := &tgCallbackQuery{ID: "cb1", Data: "cb_n:" + "1" + ":alerts", Message: &tgMessage{MessageID: 10}}
	cbSpoof.From.ID = 999
	cbSpoof.Message.Chat.ID = 501
	cbSpoof.Message.Chat.Type = "private"
	n.HandleCallbackQuery(ctx, botTok, cbSpoof)
	m1Check, _ := store.GetMemberByIDInCarpoolContext(ctx, cp.ID, m1.ID)
	if !m1Check.TGNotifyAlerts {
		t.Fatalf("spoofed callback must not toggle alerts")
	}

	cbValid := &tgCallbackQuery{ID: "cb2", Data: "cb_n:" + "1" + ":alerts", Message: &tgMessage{MessageID: 11}}
	cbValid.From.ID = 501
	cbValid.Message.Chat.ID = 501
	cbValid.Message.Chat.Type = "private"
	n.HandleCallbackQuery(ctx, botTok, cbValid)
	m1After, _ := store.GetMemberByIDInCarpoolContext(ctx, cp.ID, m1.ID)
	if m1After.TGNotifyAlerts {
		t.Fatalf("valid callback should toggle alerts off")
	}
	mu.Lock()
	editCnt := len(editedTexts)
	ansCnt := len(answered)
	mu.Unlock()
	if editCnt != 1 || ansCnt != 2 {
		t.Fatalf("expected 1 editMessageText and 2 answerCallbackQuery calls, got edit=%d ans=%d", editCnt, ansCnt)
	}

	// 6. Personal digest privacy (ZERO leak of BobPrivate or bob@example.com to Alice)
	nowUTC := time.Now().UTC()
	_, _ = store.InsertUsageEvents(cp.ID, m1.ID, []scanner.UsageRecord{
		{SessionHash: "s1", StepIndex: 1, CreatedAt: nowUTC.Add(-time.Minute).Format(time.RFC3339), Model: "gemini-2.5-pro", OutputTokens: 1000},
	}, nowUTC)
	_, _ = store.InsertUsageEvents(cp.ID, m2.ID, []scanner.UsageRecord{
		{SessionHash: "s2", StepIndex: 1, CreatedAt: nowUTC.Add(-time.Minute).Format(time.RFC3339), Model: "claude-opus-5-5", OutputTokens: 2000},
	}, nowUTC)
	n.SendPersonalDigests(ctx, cp.ID, nowUTC)

	mu.Lock()
	var aliceDigest string
	for _, sm := range sentMsgs {
		if sm.chatID == "501" {
			aliceDigest = sm.text
		}
	}
	mu.Unlock()
	if aliceDigest == "" || !strings.Contains(aliceDigest, "AliceSecret") {
		t.Fatalf("expected personal digest for Alice, got %q", aliceDigest)
	}
	if strings.Contains(aliceDigest, "BobPrivate") || strings.Contains(aliceDigest, "bob@example.com") {
		t.Fatalf("personal digest leaked other member info:\n%s", aliceDigest)
	}

	// 7. SendPersonalAlert
	sent, skipped, err := n.SendPersonalAlert(*m1After, guard.PendingAlert{
		CarpoolID: cp.ID,
		MemberID:  m1.ID,
		RuleKey:   "member_window_quota:1:gemini:7d:warn",
		Severity:  "warn",
		Title:     "[个人推送车队] 配额接近预警",
		Message:   "已用 82%",
	})
	if err != nil || skipped || !sent {
		t.Fatalf("SendPersonalAlert failed: sent=%v skipped=%v err=%v", sent, skipped, err)
	}

	// 8. /unbind
	if rep := n.HandleCommandText(ctx, botTok, "501", "private", "501", "/unbind"); !strings.Contains(rep, "已解除") {
		t.Fatalf("expected unbind confirmation, got %q", rep)
	}
	m1Unbound, _ := store.GetMemberByIDInCarpoolContext(ctx, cp.ID, m1.ID)
	if m1Unbound.TGUserID != "" {
		t.Fatalf("expected m1 tg_user_id cleared, got %q", m1Unbound.TGUserID)
	}
}

func TestTelegramRedesignedACTemplates(t *testing.T) {
	assertBalanced := func(t *testing.T, label, s string) {
		t.Helper()
		var stack []string
		blockquoteDepth := 0
		for i := 0; i < len(s); i++ {
			if s[i] != '<' {
				continue
			}
			rel := strings.IndexByte(s[i:], '>')
			if rel < 0 {
				t.Fatalf("%s: unterminated tag starting at byte %d:\n%s", label, i, s)
			}
			tag := s[i : i+rel+1]
			i += rel
			switch tag {
			case "<b>", "<i>", "<code>", "<blockquote>", "<blockquote expandable>":
				if strings.HasPrefix(tag, "<blockquote") {
					blockquoteDepth++
					if blockquoteDepth > 1 {
						t.Fatalf("%s: nested %s is not allowed in Telegram HTML:\n%s", label, tag, s)
					}
				}
				stack = append(stack, tag)
			case "</b>", "</i>", "</code>", "</blockquote>":
				if len(stack) == 0 {
					t.Fatalf("%s: closing tag %s with empty stack:\n%s", label, tag, s)
				}
				top := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				switch tag {
				case "</b>":
					if top != "<b>" {
						t.Fatalf("%s: </b> closes %s:\n%s", label, top, s)
					}
				case "</i>":
					if top != "<i>" {
						t.Fatalf("%s: </i> closes %s:\n%s", label, top, s)
					}
				case "</code>":
					if top != "<code>" {
						t.Fatalf("%s: </code> closes %s:\n%s", label, top, s)
					}
				case "</blockquote>":
					if top != "<blockquote>" && top != "<blockquote expandable>" {
						t.Fatalf("%s: </blockquote> closes %s:\n%s", label, top, s)
					}
					blockquoteDepth--
				}
			default:
				t.Fatalf("%s: unexpected raw tag %q (dynamic text must be escaped):\n%s", label, tag, s)
			}
		}
		if len(stack) != 0 {
			t.Fatalf("%s: unclosed tags %v:\n%s", label, stack, s)
		}
		if blockquoteDepth != 0 {
			t.Fatalf("%s: unbalanced blockquote depth %d:\n%s", label, blockquoteDepth, s)
		}
	}

	// blockAfter 严格锚定标题所在行：标题行结束后换行必须紧接 openTag，
	// 不允许跨过空行/其他章节去抓后面的 blockquote。
	blockAfter := func(t *testing.T, s, heading, openTag string) (string, bool) {
		t.Helper()
		hi := strings.Index(s, heading)
		if hi < 0 {
			return "", false
		}
		rel := strings.IndexByte(s[hi:], '\n')
		if rel < 0 {
			return "", false
		}
		after := s[hi+rel+1:]
		if !strings.HasPrefix(after, openTag) {
			return "", false
		}
		ci := strings.Index(after, "</blockquote>")
		if ci < 0 {
			return "", false
		}
		return after[:ci+len("</blockquote>")], true
	}

	// tgFormatUSD
	for _, tc := range []struct {
		in   float64
		want string
	}{
		{0, "$0.00"},
		{12.345, "$12.35"},
		{999.999, "$1,000"},
		{2400, "$2,400"},
		{2400.5, "$2,400.50"},
		{1234567.89, "$1,234,567.89"},
		{-5, "$0.00"},
		{math.NaN(), "$0.00"},
		{math.Inf(1), "$0.00"},
		{math.Inf(-1), "$0.00"},
	} {
		if got := tgFormatUSD(tc.in); got != tc.want {
			t.Fatalf("tgFormatUSD(%v) = %q, want %q", tc.in, got, tc.want)
		}
	}

	// tgWindowTag
	for _, tc := range []struct{ in, want string }{
		{"today", "<code>今日</code>"},
		{"5h", "<code>5h\u00a0\u00a0</code>"},
		{"7d", "<code>7d\u00a0\u00a0</code>"},
		{"30d", "<code>30d\u00a0</code>"},
		{"<custom>&", "<code>&lt;custom&gt;&amp;</code>"},
	} {
		if got := tgWindowTag(tc.in); got != tc.want {
			t.Fatalf("tgWindowTag(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	// tgSortQuotas sorts by window order without mutating the input.
	in := []guard.MemberQuotaSummary{
		{WindowKey: "30d"}, {WindowKey: "today"}, {WindowKey: "7d"}, {WindowKey: "5h"},
	}
	before := append([]guard.MemberQuotaSummary(nil), in...)
	sorted := tgSortQuotas(in)
	wantOrder := []string{"today", "5h", "7d", "30d"}
	for i, want := range wantOrder {
		if sorted[i].WindowKey != want {
			t.Fatalf("tgSortQuotas order[%d] = %q, want %q", i, sorted[i].WindowKey, want)
		}
	}
	for i := range in {
		if in[i].WindowKey != before[i].WindowKey {
			t.Fatalf("tgSortQuotas mutated input at %d: %q -> %q", i, before[i].WindowKey, in[i].WindowKey)
		}
	}

	// tgRuleStatusMeta never emits 🔵 or [ok].
	for _, tc := range []struct{ in, emoji, label string }{
		{"ok", "🟢", "正常"},
		{" OK ", "🟢", "正常"},
		{"warn", "🟡", "预警"},
		{"critical", "🔴", "触限"},
	} {
		emoji, label := tgRuleStatusMeta(tc.in)
		if emoji != tc.emoji || label != tc.label {
			t.Fatalf("tgRuleStatusMeta(%q) = (%q,%q), want (%q,%q)", tc.in, emoji, label, tc.emoji, tc.label)
		}
		if emoji == "🔵" || strings.Contains(label, "[ok]") {
			t.Fatalf("tgRuleStatusMeta(%q) leaked legacy ok rendering", tc.in)
		}
	}

	loc := guard.DefaultLocation()
	n := New(nil, nil, loc)
	nowUTC := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)

	poolSummaries := func(gemRemain, claRemain float64, todayGem float64) map[string]map[string]guard.PoolSummary {
		return map[string]map[string]guard.PoolSummary{
			"gemini": {
				"7d":    {Pool: "gemini", WindowKey: "7d", RemainingPct: gemRemain, EffectiveCapUSD: 10, SpentUSD: 10 - gemRemain/10, ResetTime: nowUTC.Add(5 * time.Hour).Format(time.RFC3339)},
				"today": {Pool: "gemini", WindowKey: "today", SpentUSD: todayGem},
			},
			"claude_gpt": {
				"7d": {Pool: "claude_gpt", WindowKey: "7d", RemainingPct: claRemain, EffectiveCapUSD: 10, SpentUSD: 10 - claRemain/10},
			},
		}
	}

	baseRep := func() *guard.EvaluationReport {
		return &guard.EvaluationReport{
			Carpool:          storage.Carpool{ID: 1, Name: "星舰<队>"},
			ResolvedPlanName: "Ultra <20x>",
			Pools: []guard.PoolSummary{
				{Pool: "gemini", WindowKey: "7d", RemainingPct: 72, EffectiveCapUSD: 10, SpentUSD: 2.8},
				{Pool: "claude_gpt", WindowKey: "7d", RemainingPct: 55, EffectiveCapUSD: 10, SpentUSD: 4.5},
				{Pool: "gemini", WindowKey: "today", SpentUSD: 1.25},
			},
			AllPoolSummaries: poolSummaries(72, 55, 1.25),
		}
	}

	// Active Gemini + idle Claude + ok rules + one promotional alert rule.
	rep := baseRep()
	rep.Members = []guard.MemberEvaluation{{
		Member:      storage.Member{ID: 7, Name: "Alice<X>"},
		GeminiSpent: 1.25,
		ClaudeSpent: 0,
		TotalSpent:  1.25,
		TopModels:   []guard.ModelBreakdown{{Model: "gemini-2.5<pro>", SpentUSD: 1.25, SharePct: 100}},
		Quotas: []guard.MemberQuotaSummary{
			{Pool: "gemini", WindowKey: "7d", CapUSD: 10, SpentUSD: 1.25, UsedPct: 12.5, Status: "ok"},
			{Pool: "claude_gpt", WindowKey: "7d", CapUSD: 10, SpentUSD: 0, UsedPct: 0, Status: "ok"},
		},
		RuleStatuses: []guard.RuleStatus{
			{Name: "每周<限>额", Status: "ok", UsedPct: 12.5},
			{Name: "紧急规则", Status: "critical", UsedPct: 100},
		},
	}}
	member := storage.Member{ID: 7, Name: "Alice<X>"}
	out := n.FormatPersonalDigestText(rep, member, nowUTC)
	assertBalanced(t, "personal digest", out)

	if !strings.Contains(out, "📊 <b>我的额度</b>") {
		t.Fatalf("expected active quota block, got:\n%s", out)
	}
	if !strings.Contains(out, "<blockquote expandable>") {
		t.Fatalf("expected idle Claude + ok rules inside expandable block, got:\n%s", out)
	}
	if !strings.Contains(out, "Claude &amp; GPT 池：全窗口空闲") {
		t.Fatalf("expected idle Claude preview line, got:\n%s", out)
	}
	if !strings.Contains(out, "🟢 每周&lt;限&gt;额") {
		t.Fatalf("expected escaped ok rule with green status in fold, got:\n%s", out)
	}
	if strings.Contains(out, "[ok]") {
		t.Fatalf("personal digest must not contain [ok]:\n%s", out)
	}
	if strings.Contains(out, "<code>▰") || strings.Contains(out, "<code>▱") {
		t.Fatalf("progress bars must not be wrapped in <code>:\n%s", out)
	}
	if !strings.Contains(out, "<code>gemini-2.5&lt;pro&gt;</code> (100%)") {
		t.Fatalf("expected escaped TopModels inline, got:\n%s", out)
	}
	alertIdx := strings.Index(out, "🛡️ <b>风控预警</b>")
	foldIdx := strings.Index(out, "<blockquote expandable>")
	if alertIdx < 0 || foldIdx < 0 || alertIdx > foldIdx {
		t.Fatalf("expected warning rule promoted outside fold, alertIdx=%d foldIdx=%d:\n%s", alertIdx, foldIdx, out)
	}
	if !strings.Contains(out, "🔴 紧急规则 · <b>100.0%</b>（触限）") {
		t.Fatalf("expected warning rule line, got:\n%s", out)
	}
	if !strings.Contains(out, "星舰&lt;队&gt;") {
		t.Fatalf("expected escaped carpool name, got:\n%s", out)
	}
	// Privacy: inferred ResolvedPlanName must never reach the personal digest.
	if strings.Contains(out, "Ultra") || strings.Contains(out, "✦") {
		t.Fatalf("personal digest leaked ResolvedPlanName: %s", out)
	}

	// Section membership: promoted alert outside the fold, idle/ok details only inside it.
	alertBlock, ok := blockAfter(t, out, "🛡️ <b>风控预警</b>", "<blockquote>")
	if !ok {
		t.Fatalf("missing 风控预警 block:\n%s", out)
	}
	if !strings.Contains(alertBlock, "紧急规则") {
		t.Fatalf("promoted rule missing from 风控预警 block:\n%s", alertBlock)
	}
	foldBlock, ok := blockAfter(t, out, "📎 <b>次要明细与风控</b>", "<blockquote expandable>")
	if !ok {
		t.Fatalf("missing expandable details block:\n%s", out)
	}
	if strings.Contains(foldBlock, "紧急规则") {
		t.Fatalf("promoted rule duplicated inside expandable block:\n%s", foldBlock)
	}
	if !strings.Contains(foldBlock, "每周&lt;限&gt;额") {
		t.Fatalf("ok rule missing from expandable block:\n%s", foldBlock)
	}
	activeBlock, ok := blockAfter(t, out, "📊 <b>我的额度</b>", "<blockquote>")
	if !ok {
		t.Fatalf("missing active quota block:\n%s", out)
	}
	if strings.Contains(activeBlock, "每周&lt;限&gt;额") || strings.Contains(activeBlock, "Claude &amp; GPT 池") {
		t.Fatalf("idle pool/ok rule leaked into active block:\n%s", activeBlock)
	}

	// Configured plan metadata IS shown (escaped); inferred plan is not.
	configured := baseRep()
	configured.Carpool.PlanName = "Ultra <20x>"
	configured.Members = rep.Members
	configuredOut := n.FormatPersonalDigestText(configured, member, nowUTC)
	assertBalanced(t, "configured plan digest", configuredOut)
	if !strings.Contains(configuredOut, "✦ <i>Ultra &lt;20x&gt;</i>") {
		t.Fatalf("expected escaped configured plan, got:\n%s", configuredOut)
	}
	inferred := baseRep()
	inferred.ResolvedPlanName = "Google AI Ultra（推算）"
	inferred.PlanSource = "inferred"
	inferred.Members = rep.Members
	inferredOut := n.FormatPersonalDigestText(inferred, member, nowUTC)
	assertBalanced(t, "inferred plan digest", inferredOut)
	if strings.Contains(inferredOut, "Google AI Ultra") || strings.Contains(inferredOut, "推算") {
		t.Fatalf("inferred plan leaked into personal digest:\n%s", inferredOut)
	}

	// Two-member privacy: peer name, spend, cap and rule name never appear.
	twoMember := baseRep()
	twoMember.Members = append([]guard.MemberEvaluation{}, rep.Members...)
	twoMember.Members = append(twoMember.Members, guard.MemberEvaluation{
		Member:      storage.Member{ID: 8, Name: "BobSecret"},
		GeminiSpent: 99.99,
		TotalSpent:  99.99,
		Quotas: []guard.MemberQuotaSummary{
			{Pool: "gemini", WindowKey: "7d", CapUSD: 1234.56, SpentUSD: 99.99, UsedPct: 8.1, Status: "ok"},
		},
		RuleStatuses: []guard.RuleStatus{{Name: "BobRule", Status: "ok", UsedPct: 8.1}},
	})
	twoOut := n.FormatPersonalDigestText(twoMember, member, nowUTC)
	assertBalanced(t, "two-member personal digest", twoOut)
	for _, secret := range []string{"BobSecret", "99.99", "1,234", "BobRule"} {
		if strings.Contains(twoOut, secret) {
			t.Fatalf("personal digest leaked peer field %q:\n%s", secret, twoOut)
		}
	}

	// Both pools idle still renders a clean expandable section.
	idleRep := baseRep()
	idleRep.Members = []guard.MemberEvaluation{{
		Member: storage.Member{ID: 7, Name: "Alice<X>"},
		Quotas: []guard.MemberQuotaSummary{
			{Pool: "gemini", WindowKey: "today", CapUSD: 10, SpentUSD: 0, UsedPct: 0, Status: "ok"},
			{Pool: "claude_gpt", WindowKey: "today", CapUSD: 10, SpentUSD: 0, UsedPct: 0, Status: "ok"},
		},
	}}
	idleOut := n.FormatPersonalDigestText(idleRep, member, nowUTC)
	assertBalanced(t, "idle personal digest", idleOut)
	if !strings.Contains(idleOut, "<blockquote expandable>") || !strings.Contains(idleOut, "全窗口空闲") {
		t.Fatalf("expected idle pools inside expandable block, got:\n%s", idleOut)
	}
	if strings.Contains(idleOut, "📊 <b>我的额度</b>") {
		t.Fatalf("idle-only digest must not render active quota block, got:\n%s", idleOut)
	}

	// Missing/partial summaries must be explicit, never fabricated as 0%/$0.00.
	partialStatus := tgRenderStatusPoolsCard(map[string]map[string]guard.PoolSummary{
		"gemini": {
			"7d": {Pool: "gemini", WindowKey: "7d", RemainingPct: 50, SpentUSD: 5, EffectiveCapUSD: 10},
		},
	}, nowUTC, loc)
	assertBalanced(t, "partial /status pools", partialStatus)
	if got := strings.Count(partialStatus, "暂无数据"); got != 5 {
		t.Fatalf("/status missing windows: expected 5 暂无数据 rows, got %d:\n%s", got, partialStatus)
	}
	if !strings.Contains(partialStatus, "<b>50.0%</b>") {
		t.Fatalf("/status known 7d row must render <b>50.0%%</b>:\n%s", partialStatus)
	}
	halves := strings.Split(partialStatus, tgDivider)
	if len(halves) != 2 {
		t.Fatalf("expected Gemini/Claude halves split by divider, got %d:\n%s", len(halves), partialStatus)
	}
	unavailable := map[string]string{
		"gemini-5h":  "⚪ <code>5h\u00a0\u00a0</code> 暂无数据",
		"gemini-30d": "⚪ <code>30d\u00a0</code> 暂无数据",
	}
	for name, want := range unavailable {
		if !strings.Contains(halves[0], want) {
			t.Fatalf("Gemini half missing %s row %q:\n%s", name, want, halves[0])
		}
	}
	for _, want := range []string{
		"⚪ <code>5h\u00a0\u00a0</code> 暂无数据",
		"⚪ <code>7d\u00a0\u00a0</code> 暂无数据",
		"⚪ <code>30d\u00a0</code> 暂无数据",
	} {
		if !strings.Contains(halves[1], want) {
			t.Fatalf("Claude half missing row %q:\n%s", want, halves[1])
		}
	}
	for _, bad := range []string{"🔴", "<b>0.0%</b>", "$0.00/$0.00"} {
		if strings.Contains(partialStatus, bad) {
			t.Fatalf("/status fabricated %q for missing windows:\n%s", bad, partialStatus)
		}
	}

	missingWeek := tgRenderSharedPoolsCard(nil, map[string]map[string]guard.PoolSummary{
		"gemini": {"today": {Pool: "gemini", WindowKey: "today", SpentUSD: 1.23}},
	}, true, nowUTC, loc)
	assertBalanced(t, "shared card missing week", missingWeek)
	if !strings.Contains(missingWeek, "今日 <b>$1.23</b>") || !strings.Contains(missingWeek, "暂无周期水位数据") {
		t.Fatalf("expected known today spend + missing week marker, got:\n%s", missingWeek)
	}
	if strings.Contains(missingWeek, "$0.00") {
		t.Fatalf("shared card fabricated $0.00 for missing week:\n%s", missingWeek)
	}

	missingToday := tgRenderSharedPoolsCard(nil, map[string]map[string]guard.PoolSummary{
		"gemini": {"7d": {Pool: "gemini", WindowKey: "7d", RemainingPct: 55, SpentUSD: 4.5, EffectiveCapUSD: 10}},
	}, true, nowUTC, loc)
	assertBalanced(t, "shared card missing today", missingToday)
	if !strings.Contains(missingToday, "今日 暂无数据") || strings.Contains(missingToday, "今日 <b>$0.00</b>") {
		t.Fatalf("expected 今日 暂无数据 instead of $0.00, got:\n%s", missingToday)
	}

	bothMissing := tgRenderSharedPoolsCard(nil, nil, true, nowUTC, loc)
	if bothMissing != "<blockquote>• 暂无池水位数据</blockquote>" {
		t.Fatalf("expected empty-pool fallback, got %q", bothMissing)
	}

	// tgSanitizeAlertLog strips expandable blockquote tags cleanly.
	sanitized := tgSanitizeAlertLog("<blockquote expandable>hi <b>x</b>\n" + tgDivider + "</blockquote>")
	if strings.ContainsAny(sanitized, "<>") || !strings.Contains(sanitized, "hi x") {
		t.Fatalf("expected tag-free sanitized log, got %q", sanitized)
	}

	// Handler-level coverage: /status & /me with real engine data + a warn rule.
	store, err := storage.OpenServerStore(":memory:")
	if err != nil {
		t.Fatalf("OpenServerStore: %v", err)
	}
	defer store.Close()

	cp, _, _ := store.CreateCarpool("星舰<b>队</b>", 0)
	m1, _, _ := store.CreateMember(cp.ID, "alice@example.com", "Alice<X>", "", "901", storage.RoleAdmin, 1, -1, -1)
	_, _, _ = store.CreateMember(cp.ID, "bob@example.com", "Bob2", "", "902", storage.RoleMember, 1, -1, -1)
	_, _, _ = store.CreateMember(cp.ID, "carol@example.com", "Carol3", "", "903", storage.RoleMember, 1, -1, -1)
	_, _, _ = store.CreateMember(cp.ID, "dave@example.com", "Dave4", "", "904", storage.RoleMember, 1, -1, -1)
	_, _ = store.UpdateTelegramConfig(cp.ID, storage.TelegramConfig{
		Enabled:     true,
		BotToken:    "999:ACTTOK",
		AdminChatID: "901",
	})
	// 固定引擎时钟在 Asia/Shanghai 当日 14:00（UTC 06:00），避免跨零点导致的
	// calendar_day 规则从 warn 退化为 ok 的时序抖动。
	fixedNow := time.Date(2026, 12, 27, 6, 0, 0, 0, time.UTC)
	_, _ = store.InsertUsageEvents(cp.ID, m1.ID, []scanner.UsageRecord{
		{SessionHash: "act1", StepIndex: 1, CreatedAt: fixedNow.Add(-5 * time.Minute).Format(time.RFC3339), Model: "gemini-4-neon", OutputTokens: 200000},
	}, fixedNow)
	if _, err := store.CreateLimitRule(cp.ID, storage.LimitRule{
		MemberID:        m1.ID,
		Name:            "每日<硬>限",
		Pool:            "gemini",
		WindowType:      "calendar_day",
		Basis:           "member_quota",
		ReferenceWindow: "7d",
		WarnPct:         0.0001,
		LimitPct:        0,
		Enabled:         true,
	}); err != nil {
		t.Fatalf("CreateLimitRule: %v", err)
	}

	eng := guard.New(store, loc, nil)
	eng.SetNowFunc(func() time.Time { return fixedNow })
	hn := New(store, eng, loc)
	ctx := context.Background()

	statusReply := hn.HandleCommandText(ctx, "999:ACTTOK", "901", "private", "901", "/status")
	assertBalanced(t, "/status", statusReply)
	if !strings.Contains(statusReply, "风控预警") || !strings.Contains(statusReply, "（预警）") {
		t.Fatalf("expected promoted warn rule in /status, got:\n%s", statusReply)
	}
	if strings.Contains(statusReply, "[ok]") {
		t.Fatalf("/status must not contain [ok]:\n%s", statusReply)
	}
	if !strings.Contains(statusReply, "Alice&lt;X&gt;") || !strings.Contains(statusReply, "每日&lt;硬&gt;限") {
		t.Fatalf("expected escaped member/rule names in /status, got:\n%s", statusReply)
	}
	if !strings.Contains(statusReply, "<blockquote expandable>") {
		t.Fatalf("expected member/rule details in expandable fold for /status, got:\n%s", statusReply)
	}
	statusAlert, ok := blockAfter(t, statusReply, "🛡️ <b>风控预警</b>", "<blockquote>")
	if !ok || !strings.Contains(statusAlert, "每日&lt;硬&gt;限") {
		t.Fatalf("promoted rule missing from /status 风控预警 block:\n%s", statusReply)
	}
	statusFold, ok := blockAfter(t, statusReply, "📎 <b>成员消耗与规则明细</b>", "<blockquote expandable>")
	if !ok {
		t.Fatalf("missing /status expandable member fold:\n%s", statusReply)
	}
	if strings.Contains(statusFold, "每日&lt;硬&gt;限") {
		t.Fatalf("warn rule duplicated inside /status expandable fold:\n%s", statusFold)
	}
	if !strings.Contains(statusFold, "Alice&lt;X&gt;") {
		t.Fatalf("expected member detail inside /status fold:\n%s", statusFold)
	}

	meReply := hn.HandleCommandText(ctx, "999:ACTTOK", "901", "private", "901", "/me")
	assertBalanced(t, "/me", meReply)
	if !strings.Contains(meReply, "风控预警") || !strings.Contains(meReply, "（预警）") {
		t.Fatalf("expected promoted warn rule in /me, got:\n%s", meReply)
	}
	if strings.Contains(meReply, "[ok]") {
		t.Fatalf("/me must not contain [ok]:\n%s", meReply)
	}
	if !strings.Contains(meReply, "Alice&lt;X&gt;") || !strings.Contains(meReply, "每日&lt;硬&gt;限") {
		t.Fatalf("expected escaped member/rule names in /me, got:\n%s", meReply)
	}
	meAlert, ok := blockAfter(t, meReply, "🛡️ <b>风控预警</b>", "<blockquote>")
	if !ok || !strings.Contains(meAlert, "每日&lt;硬&gt;限") {
		t.Fatalf("promoted rule missing from /me 风控预警 block:\n%s", meReply)
	}
	meFold, ok := blockAfter(t, meReply, "📎 <b>次要明细与风控</b>", "<blockquote expandable>")
	if !ok {
		t.Fatalf("missing /me expandable details block:\n%s", meReply)
	}
	if strings.Contains(meFold, "每日&lt;硬&gt;限") {
		t.Fatalf("warn rule duplicated inside /me expandable block:\n%s", meFold)
	}
	if !strings.Contains(meFold, "Claude &amp; GPT 池：全窗口空闲") {
		t.Fatalf("expected idle Claude inside /me expandable block:\n%s", meFold)
	}
	meActive, ok := blockAfter(t, meReply, "📊 <b>我的额度</b>", "<blockquote>")
	if !ok {
		t.Fatalf("missing /me active quota block:\n%s", meReply)
	}
	if strings.Contains(meActive, "Claude &amp; GPT 池") {
		t.Fatalf("idle Claude leaked into /me active quota block:\n%s", meActive)
	}

	// Team digest: >3 members puts Top3 in normal blockquote, ranks 4+ in expandable.
	digest := hn.HandleCommandText(ctx, "999:ACTTOK", "901", "private", "901", "/digest")
	assertBalanced(t, "/digest command", digest)
	digestText, err := hn.FormatDigestTextContext(ctx, cp.ID)
	if err != nil {
		t.Fatalf("FormatDigestTextContext: %v", err)
	}
	assertBalanced(t, "team digest", digestText)
	if !strings.Contains(digestText, "<blockquote expandable>") || !strings.Contains(digestText, "其余 1 位成员") {
		t.Fatalf("expected ranks 4+ inside expandable fold, got:\n%s", digestText)
	}
	firstFold := strings.Index(digestText, "<blockquote expandable>")
	if firstFold < 0 {
		t.Fatalf("missing expandable fold:\n%s", digestText)
	}
	if !strings.Contains(digestText[:firstFold], "🥇") {
		t.Fatalf("expected Top 3 before fold, got:\n%s", digestText)
	}
	topBlock, ok := blockAfter(t, digestText, "🏆 <b>今日消费排行</b>", "<blockquote>")
	if !ok {
		t.Fatalf("missing team digest Top 3 block:\n%s", digestText)
	}
	for _, name := range []string{"Alice&lt;X&gt;", "Bob2", "Carol3"} {
		if !strings.Contains(topBlock, name) {
			t.Fatalf("Top 3 block missing %q:\n%s", name, topBlock)
		}
	}
	if strings.Contains(topBlock, "Dave4") {
		t.Fatalf("rank 4 leaked into Top 3 block:\n%s", topBlock)
	}
	restFold, ok := blockAfter(t, digestText, "📎 <b>其余 1 位成员</b>", "<blockquote expandable>")
	if !ok {
		t.Fatalf("missing ranks 4+ expandable block:\n%s", digestText)
	}
	if !strings.Contains(restFold, "Dave4") {
		t.Fatalf("expected Dave4 inside ranks 4+ block:\n%s", restFold)
	}
	for _, name := range []string{"Alice&lt;X&gt;", "Bob2", "Carol3"} {
		if strings.Contains(restFold, name) {
			t.Fatalf("Top 3 member %q duplicated in ranks 4+ block:\n%s", name, restFold)
		}
	}

	// <=3 members has no expandable fold.
	cpSmall, _, _ := store.CreateCarpool("小队", 0)
	_, _, _ = store.CreateMember(cpSmall.ID, "s1@example.com", "Solo1", "", "911", storage.RoleMember, 1, -1, -1)
	_, _, _ = store.CreateMember(cpSmall.ID, "s2@example.com", "Solo2", "", "912", storage.RoleMember, 1, -1, -1)
	_, _ = store.UpdateTelegramConfig(cpSmall.ID, storage.TelegramConfig{
		Enabled:     true,
		BotToken:    "912:SMALLTOK",
		AdminChatID: "911",
	})
	smallDigest, err := hn.FormatDigestTextContext(ctx, cpSmall.ID)
	if err != nil {
		t.Fatalf("FormatDigestTextContext small: %v", err)
	}
	assertBalanced(t, "small team digest", smallDigest)
	if strings.Contains(smallDigest, "<blockquote expandable>") {
		t.Fatalf("<=3 members must not render expandable fold, got:\n%s", smallDigest)
	}

	// All four layouts: balanced non-nested HTML, no legacy [ok], unwrapped bars.
	for name, s := range map[string]string{
		"personal digest": out,
		"team digest":     digestText,
		"/status":         statusReply,
		"/me":             meReply,
	} {
		assertBalanced(t, "final "+name, s)
		if strings.Contains(s, "[ok]") {
			t.Fatalf("%s must not contain [ok]:\n%s", name, s)
		}
		if strings.Contains(s, "<code>▰") || strings.Contains(s, "<code>▱") {
			t.Fatalf("%s must not wrap progress bars in <code>:\n%s", name, s)
		}
	}
}

func TestFormatAlertHTMLPoolOfficialResetIcon(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	alert := guard.PendingAlert{
		CarpoolID: 1,
		RuleKey:   "pool_official_reset:gemini-weekly",
		Severity:  "info",
		Title:     "[测试车队] Gemini 7d 周池检测到官方重置",
		Message:   "官方剩余从 26.0% 回升至 99.0%，已自动将 7d 与 30d 统计起点对齐至 2026-12-29 08:15（今日历史账单完整保留）。",
	}
	out := formatAlertHTML(alert, time.Date(2026, 12, 29, 12, 0, 0, 0, loc))
	if !strings.Contains(out, "🔄") {
		t.Fatalf("expected official reset icon 🔄, got:\n%s", out)
	}
	if !strings.Contains(out, "检测到官方重置") {
		t.Fatalf("expected reset title in output, got:\n%s", out)
	}
}

func TestTelegramTodayQuotaNoFalseCriticalAndNeutralDisplay(t *testing.T) {
	store, err := storage.OpenServerStore(":memory:")
	if err != nil {
		t.Fatalf("OpenServerStore: %v", err)
	}
	defer store.Close()

	cp, _, err := store.CreateCarpool("今日统计回归车队", 4)
	if err != nil {
		t.Fatalf("CreateCarpool: %v", err)
	}
	m1, _, _ := store.CreateMember(cp.ID, "alice@example.com", "Alice", "", "951", storage.RoleAdmin, 1, -1, -1)
	_, _, _ = store.CreateMember(cp.ID, "bob@example.com", "Bob", "", "952", storage.RoleMember, 1, -1, -1)
	_, _, _ = store.CreateMember(cp.ID, "carol@example.com", "Carol", "", "953", storage.RoleMember, 1, -1, -1)
	_, _, _ = store.CreateMember(cp.ID, "dave@example.com", "Dave", "", "954", storage.RoleMember, 1, -1, -1)
	_, _ = store.UpdateTelegramConfig(cp.ID, storage.TelegramConfig{
		Enabled:     true,
		BotToken:    "951:TODAYTOK",
		AdminChatID: "951",
	})

	// 固定时钟在 Asia/Shanghai 当日 20:00（UTC 12:00）：
	// Alice 今日分两次消费 Gemini：上午 09:00 $180 + 下午 18:00 $60 = $240（占 7d 个人额度 $600 的 40%，远超 7d/7 的 $85.71），
	// 同时 5h 仅消费 $60 / $150 = 40%，7d = 40%，30d = 10%，全部真实限额窗口均为正常。
	loc := guard.DefaultLocation()
	fixedNow := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	if _, err := store.InsertUsageEvents(cp.ID, m1.ID, []scanner.UsageRecord{
		{
			SessionHash:  "todayme000000001",
			StepIndex:    1,
			CreatedAt:    fixedNow.Add(-11 * time.Hour).Format(time.RFC3339),
			Model:        "gemini-4-carbon-high",
			OutputTokens: 3_000_000, // $180
		},
		{
			SessionHash:  "todayme000000002",
			StepIndex:    1,
			CreatedAt:    fixedNow.Add(-2 * time.Hour).Format(time.RFC3339),
			Model:        "gemini-4-carbon-high",
			OutputTokens: 1_000_000, // $60
		},
	}, fixedNow); err != nil {
		t.Fatalf("InsertUsageEvents: %v", err)
	}

	eng := guard.New(store, loc, nil)
	eng.SetNowFunc(func() time.Time { return fixedNow })
	n := New(store, eng, loc)
	ctx := context.Background()

	meReply := n.HandleCommandText(ctx, "951:TODAYTOK", "951", "private", "951", "/me")
	if !strings.Contains(meReply, "🔵 <b>Gemini 池</b> · 🟢 正常") {
		t.Fatalf("expected Gemini pool status 🟢 正常 in /me, got:\n%s", meReply)
	}
	if strings.Contains(meReply, "🔵 <b>Gemini 池</b> · 🔴 触限") || strings.Contains(meReply, "🔵 <b>Gemini 池</b> · 🟡 预警") {
		t.Fatalf("Gemini pool must not be flagged critical/warn due to today spend, got:\n%s", meReply)
	}
	if !strings.Contains(meReply, "🔹 <code>今日</code> <b>$240.00</b> · 占 7d <b>40.0%</b>") {
		t.Fatalf("expected neutral today row with 7d share in /me, got:\n%s", meReply)
	}
	if strings.Contains(meReply, "🔴 <code>今日</code>") || strings.Contains(meReply, "🟡 <code>今日</code>") || strings.Contains(meReply, "$85.71") {
		t.Fatalf("today row must not show alert light or 7d/7 cap, got:\n%s", meReply)
	}
	if !strings.Contains(meReply, "⚪ <code>今日</code> $0.00") {
		t.Fatalf("expected zero-spend Claude today row in expandable block, got:\n%s", meReply)
	}

	// 同步验证个人日报中的相同渲染口径
	repToday, err := eng.EvaluateCarpoolContext(ctx, cp.ID, "today")
	if err != nil {
		t.Fatalf("EvaluateCarpoolContext: %v", err)
	}
	personalDigest := n.FormatPersonalDigestText(repToday, *m1, fixedNow)
	if !strings.Contains(personalDigest, "🔵 <b>Gemini 池</b> · 🟢 正常") ||
		!strings.Contains(personalDigest, "🔹 <code>今日</code> <b>$240.00</b> · 占 7d <b>40.0%</b>") {
		t.Fatalf("unexpected personal digest today rendering:\n%s", personalDigest)
	}

	// 防御性边界：即使入参手工构造了 today=critical，tgPoolWorstStatusMeta 仍跳过 today
	emoji, label := tgPoolWorstStatusMeta([]guard.MemberQuotaSummary{
		{WindowKey: "today", Status: "critical", UsedPct: 280},
		{WindowKey: "5h", Status: "ok", UsedPct: 10},
		{WindowKey: "7d", Status: "ok", UsedPct: 40},
		{WindowKey: "30d", Status: "ok", UsedPct: 10},
	})
	if emoji != "🟢" || label != "正常" {
		t.Fatalf("tgPoolWorstStatusMeta must skip today, got %s %s", emoji, label)
	}

	// CapUSD <= 0 时仅显示今日金额；零消费时显示 ⚪ <code>今日</code> $0.00
	noCapLine := tgFormatMemberQuotaLine(guard.MemberQuotaSummary{
		WindowKey: "today", SpentUSD: 226.05, CapUSD: 0, UsedPct: 0, Status: "ok",
	}, false)
	if noCapLine != "🔹 <code>今日</code> <b>$226.05</b>" {
		t.Fatalf("unexpected CapUSD<=0 today line: %q", noCapLine)
	}
	zeroLine := tgFormatMemberQuotaLine(guard.MemberQuotaSummary{
		WindowKey: "today", SpentUSD: 0, CapUSD: 600, UsedPct: 0, Status: "ok",
	}, false)
	if zeroLine != "⚪ <code>今日</code> $0.00" {
		t.Fatalf("unexpected zero-spend today line: %q", zeroLine)
	}
}

func TestTelegramStatusUsesOfficial7dAfterRolloverWithStaleAndMidCycleOverrides(t *testing.T) {
	store, err := storage.OpenServerStore(":memory:")
	if err != nil {
		t.Fatalf("OpenServerStore: %v", err)
	}
	defer store.Close()

	loc := guard.DefaultLocation()
	fixedNow := time.Date(2026, 12, 30, 12, 29, 0, 0, time.UTC) // 2026-12-30 20:29 CST
	store.SetNowFunc(func() time.Time { return fixedNow })

	cp, _, err := store.CreateCarpool("线上复现群", 4)
	if err != nil {
		t.Fatalf("CreateCarpool: %v", err)
	}
	m1, _, err := store.CreateMember(cp.ID, "sunzk1025@example.com", "sunzk1025", "", "961", storage.RoleAdmin, 1, -1, -1)
	if err != nil {
		t.Fatalf("CreateMember m1: %v", err)
	}
	if _, _, err := store.CreateMember(cp.ID, "other@example.com", "队友B", "", "", storage.RoleMember, 1, -1, -1); err != nil {
		t.Fatalf("CreateMember m2: %v", err)
	}
	if _, err := store.UpdateTelegramConfig(cp.ID, storage.TelegramConfig{
		Enabled:     true,
		BotToken:    "961:ROLLOVERTOK",
		AdminChatID: "961",
	}); err != nil {
		t.Fatalf("UpdateTelegramConfig: %v", err)
	}
	if _, err := store.UpsertPricing(cp.ID, pricing.ModelPrice{
		ModelPattern: "gemini-tg-100", MatchType: pricing.MatchTypeExact, Pool: pricing.PoolGemini, OutputPrice: 100,
	}); err != nil {
		t.Fatalf("UpsertPricing gemini: %v", err)
	}
	if _, err := store.UpsertPricing(cp.ID, pricing.ModelPrice{
		ModelPattern: "claude-tg-100", MatchType: pricing.MatchTypeExact, Pool: pricing.PoolClaudeGPT, OutputPrice: 100,
	}); err != nil {
		t.Fatalf("UpsertPricing claude: %v", err)
	}

	// 与线上完全一致的 pool_settings.cycle_start_override
	if _, err := store.UpsertPoolSetting(cp.ID, storage.PoolSetting{
		Pool:               pricing.PoolGemini,
		Cap5hUSD:           600,
		Cap7dUSD:           2400,
		Cap30dUSD:          9600,
		CycleStartOverride: "2026-12-28T21:00:00Z",
	}); err != nil {
		t.Fatalf("UpsertPoolSetting gemini: %v", err)
	}
	if _, err := store.UpsertPoolSetting(cp.ID, storage.PoolSetting{
		Pool:               pricing.PoolClaudeGPT,
		Cap5hUSD:           25,
		Cap7dUSD:           50,
		Cap30dUSD:          200,
		CycleStartOverride: "2026-12-24T22:51:00Z",
	}); err != nil {
		t.Fatalf("UpsertPoolSetting claude_gpt: %v", err)
	}

	// 旧周期 Gemini 消费 $2,029.70（重置前）+ 新周期 Gemini 消费 $120.00（重置后）+ Claude 消费 $2.33
	if _, err := store.InsertUsageEvents(cp.ID, m1.ID, []scanner.UsageRecord{
		{SessionHash: "tg-gem-pre-00001", StepIndex: 1, CreatedAt: "2026-12-29T12:00:00Z", Model: "gemini-tg-100", OutputTokens: 20_297_000},
		{SessionHash: "tg-gem-post-0001", StepIndex: 1, CreatedAt: "2026-12-30T11:30:00Z", Model: "gemini-tg-100", OutputTokens: 1_200_000},
		{SessionHash: "tg-cld-post-0001", StepIndex: 1, CreatedAt: "2026-12-29T12:00:00Z", Model: "claude-tg-100", OutputTokens: 23_300},
	}, fixedNow); err != nil {
		t.Fatalf("InsertUsageEvents: %v", err)
	}

	// 写入与线上一致的官方快照
	for _, rec := range []scanner.OfficialQuotaRecord{
		{BucketID: "gemini-5h", RemainingFraction: 0.674178, ResetTime: "2026-12-30T13:32:24Z", ObservedAt: "2026-12-30T12:19:30Z"},
		{BucketID: "gemini-weekly", RemainingFraction: 0.946548, ResetTime: "2027-01-06T10:51:49Z", ObservedAt: "2026-12-30T12:19:30Z"},
		{BucketID: "3p-5h", RemainingFraction: 1.0, ResetTime: "", ObservedAt: "2026-12-30T12:19:30Z"},
		{BucketID: "3p-weekly", RemainingFraction: 0.609931, ResetTime: "2026-12-30T20:01:13Z", ObservedAt: "2026-12-30T12:19:30Z"},
	} {
		if err := store.UpsertQuotaSnapshotContext(context.Background(), cp.ID, rec, storage.QuotaSourceCLI, m1.ID); err != nil {
			t.Fatalf("UpsertQuotaSnapshot %s: %v", rec.BucketID, err)
		}
	}

	eng := guard.New(store, loc, nil)
	eng.SetNowFunc(func() time.Time { return fixedNow })
	n := New(store, eng, loc)
	ctx := context.Background()

	statusReply := n.HandleCommandText(ctx, "961:ROLLOVERTOK", "961", "private", "961", "/status")
	// Gemini 7d 必须显示官方剩余 94.7% (官方)、新周期消费 $120.00 与真实重置时间 01/06 18:51，
	// 不能再显示旧周期 $2,029.70 或假重置时间 01/05 05:00；30d 保留完整近 30 天历史消费 $2,149.70。
	for _, want := range []string{
		"<b>94.7%</b> · $120.00/",
		"(官方)",
		"01/06 18:51",
		"🔹 <code>30d\u00a0</code> 累计 <b>$2,149.70</b>",
		"<b>61.0%</b> · $2.33/$50.00 (官方)",
		"12/31 04:01",
		"🔹 <code>30d\u00a0</code> 累计 <b>$2.33</b>",
		"7d 合计 <b>$122.33</b>",
	} {
		if !strings.Contains(statusReply, want) {
			t.Fatalf("/status missing %q, got:\n%s", want, statusReply)
		}
	}
	for _, forbidden := range []string{"01/05 05:00", "01/01 06:51", "$2,029.70", "$5.97", "$25.60", "$2,149.70/"} {
		if strings.Contains(statusReply, forbidden) {
			t.Fatalf("/status must not contain stale value %q, got:\n%s", forbidden, statusReply)
		}
	}
	// 确认 5h 和两个 7d 共出现 4 次 "(官方)"（gemini-5h, gemini-7d, 3p-5h, 3p-7d）
	if cnt := strings.Count(statusReply, "(官方)"); cnt != 4 {
		t.Fatalf("expected all 4 official buckets (5h+7d x2) to be marked (官方), got count=%d:\n%s", cnt, statusReply)
	}

	meReply := n.HandleCommandText(ctx, "961:ROLLOVERTOK", "961", "private", "961", "/me")
	if strings.Contains(meReply, "$2,029.70") || !strings.Contains(meReply, "$120.00") {
		t.Fatalf("/me must show only post-reset Gemini 7d spend ($120.00), got:\n%s", meReply)
	}
}

func TestTelegramStatusAndMeRender30dAsPureSpendWithoutFakeCapOrAlertLight(t *testing.T) {
	store, err := storage.OpenServerStore(":memory:")
	if err != nil {
		t.Fatalf("OpenServerStore: %v", err)
	}
	defer store.Close()

	loc := guard.DefaultLocation()
	fixedNow := time.Date(2027, 1, 1, 8, 0, 0, 0, time.UTC)
	store.SetNowFunc(func() time.Time { return fixedNow })

	cp, _, err := store.CreateCarpool("30d纯统计TG群", 4)
	if err != nil {
		t.Fatalf("CreateCarpool: %v", err)
	}
	xialu, _, err := store.CreateMember(cp.ID, "xialu352@example.com", "xialu352", "", "971", storage.RoleAdmin, 1, -1, -1)
	if err != nil {
		t.Fatalf("CreateMember xialu: %v", err)
	}
	for _, name := range []string{"b", "c", "d"} {
		if _, _, err := store.CreateMember(cp.ID, name+"@example.com", name, "", "", storage.RoleMember, 1, -1, -1); err != nil {
			t.Fatalf("CreateMember %s: %v", name, err)
		}
	}
	if _, err := store.UpdateTelegramConfig(cp.ID, storage.TelegramConfig{
		Enabled:     true,
		BotToken:    "971:PURE30DTOK",
		AdminChatID: "971",
	}); err != nil {
		t.Fatalf("UpdateTelegramConfig: %v", err)
	}
	if _, err := store.UpsertPricing(cp.ID, pricing.ModelPrice{
		ModelPattern: "gem-tg30-100", MatchType: pricing.MatchTypeExact, Pool: pricing.PoolGemini, OutputPrice: 100,
	}); err != nil {
		t.Fatalf("UpsertPricing gemini: %v", err)
	}
	if _, err := store.UpsertPricing(cp.ID, pricing.ModelPrice{
		ModelPattern: "cld-tg30-10", MatchType: pricing.MatchTypeExact, Pool: pricing.PoolClaudeGPT, OutputPrice: 10,
	}); err != nil {
		t.Fatalf("UpsertPricing claude: %v", err)
	}
	if err := store.RecordCalibratedPoolCap(cp.ID, pricing.PoolGemini, "7d", "prior-7d", 2269.30, 0.20); err != nil {
		t.Fatalf("RecordCalibratedPoolCap: %v", err)
	}

	// 15 天前大额消费（超过原 30d 伪上限），5h/7d 为 0
	if _, err := store.InsertUsageEvents(cp.ID, xialu.ID, []scanner.UsageRecord{
		{SessionHash: "tg30-gem-0000001", StepIndex: 1, CreatedAt: fixedNow.Add(-15 * 24 * time.Hour).Format(time.RFC3339), Model: "gem-tg30-100", OutputTokens: 21_572_500}, // $2,157.25
		{SessionHash: "tg30-cld-0000001", StepIndex: 1, CreatedAt: fixedNow.Add(-15 * 24 * time.Hour).Format(time.RFC3339), Model: "cld-tg30-10", OutputTokens: 1_572_000},   // $15.72
	}, fixedNow); err != nil {
		t.Fatalf("InsertUsageEvents: %v", err)
	}

	eng := guard.New(store, loc, nil)
	eng.SetNowFunc(func() time.Time { return fixedNow })
	n := New(store, eng, loc)
	ctx := context.Background()

	statusReply := n.HandleCommandText(ctx, "971:PURE30DTOK", "971", "private", "971", "/status")
	for _, want := range []string{
		"🔹 <code>30d\u00a0</code> 累计 <b>$2,157.25</b>",
		"🔹 <code>30d\u00a0</code> 累计 <b>$15.72</b>",
	} {
		if !strings.Contains(statusReply, want) {
			t.Fatalf("/status missing pure 30d spend line %q, got:\n%s", want, statusReply)
		}
	}
	for _, forbidden := range []string{"$2,157.25/", "$15.72/", "$2,431.40", "$9,600"} {
		if strings.Contains(statusReply, forbidden) {
			t.Fatalf("/status must not display fake 30d cap %q, got:\n%s", forbidden, statusReply)
		}
	}

	meReply := n.HandleCommandText(ctx, "971:PURE30DTOK", "971", "private", "971", "/me")
	for _, want := range []string{
		"🔵 <b>Gemini 池</b> · 🟢 正常",
		"🟠 <b>Claude &amp; GPT 池</b> · 🟢 正常",
		"🔹 <code>30d\u00a0</code> <b>$2,157.25</b>",
		"🔹 <code>30d\u00a0</code> <b>$15.72</b>",
	} {
		if !strings.Contains(meReply, want) {
			t.Fatalf("/me missing pure 30d line %q, got:\n%s", want, meReply)
		}
	}
	for _, forbidden := range []string{"🟡 预警", "🔴 触限", "🟡 <code>30d", "🔴 <code>30d", "$2,431.40", "$2,157.25/"} {
		if strings.Contains(meReply, forbidden) {
			t.Fatalf("/me must not show 30d alert light or fake cap %q, got:\n%s", forbidden, meReply)
		}
	}

	// 防御性验证：tgPoolWorstStatusMeta 即使收到 30d=critical 也必须跳过
	emoji, label := tgPoolWorstStatusMeta([]guard.MemberQuotaSummary{
		{WindowKey: "today", Status: "critical", UsedPct: 200},
		{WindowKey: "30d", Status: "critical", UsedPct: 300},
		{WindowKey: "5h", Status: "ok", UsedPct: 5},
		{WindowKey: "7d", Status: "ok", UsedPct: 10},
	})
	if emoji != "🟢" || label != "正常" {
		t.Fatalf("tgPoolWorstStatusMeta must skip both today and 30d, got %s %s", emoji, label)
	}
	if zero30 := tgFormatMemberQuotaLine(guard.MemberQuotaSummary{WindowKey: "30d", SpentUSD: 0, CapUSD: 0, Status: "ok"}, false); zero30 != "⚪ <code>30d\u00a0</code> $0.00" {
		t.Fatalf("unexpected zero-spend 30d line: %q", zero30)
	}
}
