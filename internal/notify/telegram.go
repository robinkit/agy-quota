package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/agy-quota/agy-quota/internal/guard"
	"github.com/agy-quota/agy-quota/internal/scanner"
	"github.com/agy-quota/agy-quota/internal/storage"
	"github.com/agy-quota/agy-quota/internal/version"
)

const defaultTelegramAPIBase = "https://api.telegram.org"

var reBotTokenURL = regexp.MustCompile(`/bot[^/\s]+`)

func redactTokenError(err error, botToken string) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	msg = reBotTokenURL.ReplaceAllString(msg, "/bot[REDACTED]")
	if botToken != "" {
		msg = strings.ReplaceAll(msg, botToken, "[REDACTED]")
	}
	return errors.New(msg)
}

type pollerHandle struct {
	cancel   context.CancelFunc
	done     chan struct{}
	token    string
	retiring bool
}

type botUsernameEntry struct {
	username  string
	expiresAt time.Time
}

type bindFailEntry struct {
	count   int
	resetAt time.Time
}

const (
	botUsernameCacheTTL = 6 * time.Hour
	bindMaxFailures     = 5
	bindFailWindow      = 15 * time.Minute
)

// Notifier 管理 Telegram Bot API 发送、多车队共享 bot_token 去重长轮询与每日定时日报。
type Notifier struct {
	store      *storage.ServerStore
	engine     *guard.Engine
	loc        *time.Location
	httpClient *http.Client
	apiBase    string

	mu           sync.Mutex
	pollers      map[string]*pollerHandle
	rootCtx      context.Context
	botUserCache map[string]botUsernameEntry
	bindFails    map[string]*bindFailEntry
}

// New 创建 Telegram 通知器。
func New(store *storage.ServerStore, engine *guard.Engine, loc *time.Location) *Notifier {
	if loc == nil {
		loc = guard.DefaultLocation()
	}
	return &Notifier{
		store:        store,
		engine:       engine,
		loc:          loc,
		httpClient:   &http.Client{Timeout: 35 * time.Second},
		apiBase:      defaultTelegramAPIBase,
		pollers:      make(map[string]*pollerHandle),
		botUserCache: make(map[string]botUsernameEntry),
		bindFails:    make(map[string]*bindFailEntry),
	}
}

func (n *Notifier) SetAPIBase(base string) {
	n.apiBase = strings.TrimRight(strings.TrimSpace(base), "/")
}

func (n *Notifier) SetHTTPClient(c *http.Client) {
	if c != nil {
		n.httpClient = c
	}
}

func (n *Notifier) Start(ctx context.Context) {
	n.mu.Lock()
	n.rootCtx = ctx
	n.mu.Unlock()

	n.Reload()

	go func() {
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				n.stopAllPollers()
				return
			case <-ticker.C:
				n.checkDailyDigests(ctx, time.Now().UTC())
			}
		}
	}()
}

// Reload 根据所有车队当前 Telegram 配置热增删按 bot_token 去重的 Poller。
// 正在退出的旧 Poller 会保留在 map 中直到 done 关闭，避免快速禁/启用时出现两个重叠 Poller。
func (n *Notifier) Reload() {
	n.mu.Lock()
	defer n.mu.Unlock()

	ctx := n.rootCtx
	if ctx == nil || ctx.Err() != nil {
		return
	}
	cps, err := n.store.ListCarpoolsContext(ctx)
	if err != nil {
		return
	}

	desiredTokens := make(map[string]struct{})
	for _, cp := range cps {
		cfg, err := n.store.GetTelegramConfigRawContext(ctx, cp.ID)
		if err != nil || !cfg.Enabled {
			continue
		}
		tok := resolveEffectiveToken(cfg)
		if tok != "" {
			desiredTokens[tok] = struct{}{}
		}
	}

	for tok, h := range n.pollers {
		if _, keep := desiredTokens[tok]; !keep {
			if !h.retiring {
				h.retiring = true
				h.cancel()
			}
		}
	}

	for tok := range desiredTokens {
		if _, exists := n.pollers[tok]; exists {
			continue
		}
		pCtx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		n.pollers[tok] = &pollerHandle{cancel: cancel, done: done, token: tok}
		go n.runPoller(pCtx, tok, done)
	}
}

func (n *Notifier) ActivePollerCount() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	count := 0
	for _, h := range n.pollers {
		if !h.retiring {
			count++
		}
	}
	return count
}

func (n *Notifier) stopAllPollers() {
	n.mu.Lock()
	for _, h := range n.pollers {
		if !h.retiring {
			h.retiring = true
			h.cancel()
		}
	}
	n.mu.Unlock()
}

func resolveEffectiveToken(cfg *storage.TelegramConfig) string {
	if cfg != nil && strings.TrimSpace(cfg.BotToken) != "" {
		return strings.TrimSpace(cfg.BotToken)
	}
	return strings.TrimSpace(os.Getenv("AGY_QUOTA_TG_BOT_TOKEN"))
}

// SendAlert 实现 guard.AlertDispatcher，内部委托给 SendAlertWithReceipts。
func (n *Notifier) SendAlert(alert guard.PendingAlert) (sent bool, skipped bool, err error) {
	sentChats, skipped, err := n.SendAlertWithReceipts(alert)
	return len(sentChats) > 0, skipped, err
}

// SendAlertWithReceipts 实现 guard.ReceiptAlertDispatcher，返回实际成功投递的 chat_id 列表。
func (n *Notifier) SendAlertWithReceipts(alert guard.PendingAlert) (sentChats []string, skipped bool, err error) {
	cfg, err := n.store.GetTelegramConfigRaw(alert.CarpoolID)
	if err != nil {
		return nil, false, err
	}
	target := cfg.NotifyWarnTarget
	if alert.Severity == "critical" {
		target = cfg.NotifyCriticalTarget
	}
	chats := selectChats(cfg, target)
	tok := resolveEffectiveToken(cfg)
	if !cfg.Enabled || tok == "" || len(chats) == 0 {
		return nil, true, nil
	}

	ctx := context.Background()
	n.mu.Lock()
	if n.rootCtx != nil {
		ctx = n.rootCtx
	}
	n.mu.Unlock()
	if ctx.Err() != nil {
		return nil, false, ctx.Err()
	}

	text := formatAlertHTML(alert, time.Now().In(n.loc))
	var lastErr error
	for _, cid := range chats {
		if ctx.Err() != nil {
			lastErr = ctx.Err()
			break
		}
		if sendErr := n.SendMessageContext(ctx, tok, cid, text); sendErr != nil {
			lastErr = sendErr
		} else {
			sentChats = append(sentChats, cid)
		}
	}
	if len(sentChats) == 0 {
		if lastErr != nil {
			return nil, false, lastErr
		}
		return nil, true, nil
	}
	return sentChats, false, nil
}

// SendPersonalAlert 实现 guard.PersonalAlertDispatcher，向单个已绑定成员发送个人 DM 告警。
func (n *Notifier) SendPersonalAlert(member storage.Member, alert guard.PendingAlert) (sent bool, skipped bool, err error) {
	uid := strings.TrimSpace(member.TGUserID)
	if !member.Enabled || uid == "" {
		return false, true, nil
	}
	cfg, err := n.store.GetTelegramConfigRaw(alert.CarpoolID)
	if err != nil {
		return false, false, err
	}
	tok := resolveEffectiveToken(cfg)
	if !cfg.Enabled || tok == "" {
		return false, true, nil
	}
	ctx := context.Background()
	n.mu.Lock()
	if n.rootCtx != nil {
		ctx = n.rootCtx
	}
	n.mu.Unlock()
	if ctx.Err() != nil {
		return false, false, ctx.Err()
	}
	text := formatPersonalAlertHTML(alert, time.Now().In(n.loc))
	if sendErr := n.SendMessageContext(ctx, tok, uid, text); sendErr != nil {
		return false, false, sendErr
	}
	return true, false, nil
}

// GetBotUsername 通过 Telegram getMe 查询并缓存 6 小时 Bot 用户名（错误自动脱敏 Token）。
func (n *Notifier) GetBotUsername(ctx context.Context, carpoolID int64) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	cfg, err := n.store.GetTelegramConfigRawContext(ctx, carpoolID)
	if err != nil {
		return "", err
	}
	tok := resolveEffectiveToken(cfg)
	if tok == "" {
		return "", nil
	}
	now := time.Now().UTC()
	n.mu.Lock()
	if entry, ok := n.botUserCache[tok]; ok && entry.expiresAt.After(now) {
		u := entry.username
		n.mu.Unlock()
		return u, nil
	}
	n.mu.Unlock()

	url := fmt.Sprintf("%s/bot%s/getMe", n.apiBase, tok)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", redactTokenError(err, tok)
	}
	resp, err := n.httpClient.Do(req)
	if err != nil {
		return "", redactTokenError(err, tok)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return "", redactTokenError(fmt.Errorf("getMe status %d: %s", resp.StatusCode, strings.TrimSpace(string(raw))), tok)
	}
	var parsed struct {
		OK     bool `json:"ok"`
		Result struct {
			Username string `json:"username"`
		} `json:"result"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&parsed); err != nil {
		return "", redactTokenError(err, tok)
	}
	username := strings.TrimPrefix(strings.TrimSpace(parsed.Result.Username), "@")
	if !parsed.OK || username == "" {
		return "", errors.New("getMe 未返回有效 username")
	}
	n.mu.Lock()
	if n.botUserCache == nil {
		n.botUserCache = make(map[string]botUsernameEntry)
	}
	n.botUserCache[tok] = botUsernameEntry{username: username, expiresAt: now.Add(botUsernameCacheTTL)}
	n.mu.Unlock()
	return username, nil
}

func (n *Notifier) SendTestMessage(ctx context.Context, carpoolID int64) error {
	if ctx == nil {
		return errors.New("缺少请求上下文")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	cfg, err := n.store.GetTelegramConfigRawContext(ctx, carpoolID)
	if err != nil {
		return err
	}
	tok := resolveEffectiveToken(cfg)
	if tok == "" {
		return errors.New("未配置 Telegram Bot Token")
	}
	chats := selectChats(cfg, "both")
	if len(chats) == 0 {
		return errors.New("请先填写 admin_chat_id 或 group_chat_id")
	}
	cp, _ := n.store.GetCarpoolByID(carpoolID)
	cpName := "默认车队"
	if cp != nil {
		cpName = cp.Name
	}
	ver := strings.TrimSpace(version.Version)
	if ver == "" {
		ver = "dev"
	} else if !strings.HasPrefix(strings.ToLower(ver), "v") {
		ver = "v" + ver
	}
	msg := fmt.Sprintf(
		"✅ <b>AGY Quota · 通知测试成功</b>\n车队：<code>%s</code> · <code>%s</code>\n<blockquote>时间：<code>%s</code>\nTelegram Bot 通道与 HTML 排版校验已就绪。</blockquote>\n<i>💡 发送 /help 查看全部指令</i>",
		tgEsc(cpName),
		tgEsc(ver),
		tgEsc(time.Now().In(n.loc).Format("2006-01-02 15:04:05")),
	)
	var lastErr error
	sent := 0
	for _, cid := range chats {
		if err := ctx.Err(); err != nil {
			lastErr = err
			break
		}
		if err := n.SendMessageContext(ctx, tok, cid, msg); err != nil {
			lastErr = err
		} else {
			sent++
		}
	}
	if sent == 0 && lastErr != nil {
		return lastErr
	}
	return nil
}

// SendDigest 发送指定车队的今日汇总报告；严格尊重 ctx 取消与 notify_digest_target="none"。
func (n *Notifier) SendDigest(ctx context.Context, carpoolID int64, manual bool) error {
	if ctx == nil {
		return errors.New("缺少请求上下文")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	cfg, err := n.store.GetTelegramConfigRawContext(ctx, carpoolID)
	if err != nil {
		return err
	}
	if cfg.NotifyDigestTarget == "none" {
		if manual {
			return errors.New("当前车队日报目标设置为「不发」(none)")
		}
		return nil
	}
	tok := resolveEffectiveToken(cfg)
	if tok == "" {
		return errors.New("未配置 Telegram Bot Token")
	}
	chats := selectChats(cfg, cfg.NotifyDigestTarget)
	if len(chats) == 0 {
		return errors.New("未配置日报接收 Chat ID")
	}
	text, err := n.FormatDigestTextContext(ctx, carpoolID)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	nowUTC := time.Now().UTC()
	ruleKey := "daily_digest:" + nowUTC.In(n.loc).Format("2006-01-02")
	if manual {
		ruleKey += ":manual"
	}

	plainText := tgSanitizeAlertLog(text)
	var claimID int64
	if !manual {
		id, claimed, err := n.store.TryClaimAlertEventContext(ctx, storage.AlertEvent{
			CarpoolID:  carpoolID,
			RuleKey:    ruleKey,
			Severity:   "info",
			Title:      "每日汇总报告",
			Message:    plainText,
			TargetChat: strings.Join(chats, ","),
			SentAt:     nowUTC.Format(time.RFC3339Nano),
		}, nowUTC.Add(-20*time.Hour))
		if err != nil {
			return err
		}
		if !claimed {
			return nil
		}
		claimID = id
	}

	sentChats := make([]string, 0, len(chats))
	var lastErr error
	for _, cid := range chats {
		if err := ctx.Err(); err != nil {
			lastErr = err
			break
		}
		if err := n.SendMessageContext(ctx, tok, cid, text); err != nil {
			lastErr = err
		} else {
			sentChats = append(sentChats, cid)
		}
	}
	if len(sentChats) == 0 {
		if claimID > 0 {
			relCtx, relCancel := context.WithTimeout(context.Background(), 3*time.Second)
			_ = n.store.ReleaseAlertClaimContext(relCtx, carpoolID, claimID)
			relCancel()
		}
		if lastErr != nil {
			return lastErr
		}
		return errors.New("日报发送失败，请检查 Bot Token 与 Chat ID")
	}
	// 发送已完成，使用独立短超时上下文落盘已发送记录，避免发送后 ctx 取消丢失去重/审计记录。
	persistCtx, persistCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer persistCancel()
	if claimID > 0 {
		_ = n.store.UpdateAlertTargetChatContext(persistCtx, carpoolID, claimID, strings.Join(sentChats, ","))
	} else {
		_, _ = n.store.RecordAlertEventContext(persistCtx, storage.AlertEvent{
			CarpoolID:  carpoolID,
			RuleKey:    ruleKey,
			Severity:   "info",
			Title:      "每日汇总报告",
			Message:    plainText,
			TargetChat: strings.Join(sentChats, ","),
			SentAt:     nowUTC.Format(time.RFC3339Nano),
		})
	}
	return nil
}

func (n *Notifier) SendDigestNow(ctx context.Context, carpoolID int64, manual bool) error {
	return n.SendDigest(ctx, carpoolID, manual)
}

func (n *Notifier) FormatDigestText(carpoolID int64) (string, error) {
	return n.FormatDigestTextContext(context.Background(), carpoolID)
}

func (n *Notifier) FormatDigestTextContext(ctx context.Context, carpoolID int64) (string, error) {
	rep, err := n.engine.EvaluateCarpoolContext(ctx, carpoolID, "today")
	if err != nil {
		return "", err
	}
	nowUTC := time.Now().UTC()
	if evalT, pErr := time.Parse(time.RFC3339Nano, rep.EvaluatedAt); pErr == nil {
		nowUTC = evalT.UTC()
	}
	dateStr := nowUTC.In(n.loc).Format("2006-01-02")

	planSuffix := ""
	if strings.TrimSpace(rep.ResolvedPlanName) != "" {
		planSuffix = fmt.Sprintf(" · ✦ <i>%s</i>", tgEsc(strings.TrimSpace(rep.ResolvedPlanName)))
	}

	sections := make([]string, 0, 5)
	sections = append(sections, fmt.Sprintf("📊 <b>AGY Quota · 每日简报</b>\n车队 <b>%s</b>%s · %s",
		tgEsc(rep.Carpool.Name), planSuffix, dateStr))
	sections = append(sections, "🌊 <b>共享池水位</b>\n"+
		tgRenderSharedPoolsCard(rep.Pools, rep.AllPoolSummaries, true, nowUTC, n.loc))

	totalToday := 0.0
	for _, m := range rep.Members {
		totalToday += m.TotalSpent
	}
	var rank strings.Builder
	rank.WriteString(fmt.Sprintf("🏆 <b>今日消费排行</b> · 合计 <b>%s</b>", tgFormatUSD(totalToday)))
	if len(rep.Members) == 0 {
		rank.WriteString("\n<blockquote>• 暂无成员用量记录</blockquote>")
	} else {
		topEnd := min(3, len(rep.Members))
		topLines := make([]string, 0, topEnd)
		for i := 0; i < topEnd; i++ {
			m := rep.Members[i]
			share := 0.0
			if totalToday > 0 {
				share = (m.TotalSpent / totalToday) * 100.0
			}
			topLines = append(topLines, fmt.Sprintf("%s <b>%s</b> · <b>%s</b> (%.1f%%)\n   G %s · C %s",
				tgRankMedal(i), tgEsc(m.Member.Name), tgFormatUSD(m.TotalSpent), share,
				tgFormatUSD(m.GeminiSpent), tgFormatUSD(m.ClaudeSpent)))
		}
		rank.WriteString("\n<blockquote>" + strings.Join(topLines, "\n") + "</blockquote>")

		if len(rep.Members) > 3 {
			endIdx := len(rep.Members)
			if endIdx > 10 {
				endIdx = 10
			}
			restTotal := 0.0
			for i := 3; i < endIdx; i++ {
				restTotal += rep.Members[i].TotalSpent
			}
			var exp strings.Builder
			restCount := endIdx - 3
			exp.WriteString(fmt.Sprintf("📎 <b>其余 %d 位成员</b> <i>（点击展开）</i>\n<blockquote expandable>", restCount))
			exp.WriteString(fmt.Sprintf("\n第 4–%d 名合计 %s · 点击查看明细", endIdx, tgFormatUSD(restTotal)))
			exp.WriteString("\n" + tgDivider)
			for i := 3; i < endIdx; i++ {
				m := rep.Members[i]
				share := 0.0
				if totalToday > 0 {
					share = (m.TotalSpent / totalToday) * 100.0
				}
				exp.WriteString(fmt.Sprintf("\n%s <b>%s</b> · %s (%.1f%%) · G %s / C %s",
					tgRankMedal(i), tgEsc(m.Member.Name), tgFormatUSD(m.TotalSpent), share,
					tgFormatUSD(m.GeminiSpent), tgFormatUSD(m.ClaudeSpent)))
			}
			exp.WriteString("</blockquote>")
			rank.WriteString("\n" + exp.String())
		}
	}
	sections = append(sections, rank.String())

	if len(rep.UnconfiguredModels) > 0 {
		escaped := make([]string, 0, len(rep.UnconfiguredModels))
		for _, m := range rep.UnconfiguredModels {
			escaped = append(escaped, "<code>"+tgEsc(m)+"</code>")
		}
		sections = append(sections, "🧩 未定价模型："+strings.Join(escaped, ", "))
	}

	sections = append(sections, "<i>💡 发送 /status 查看实时水位 · /me 查看个人额度</i>")
	return strings.Join(sections, "\n\n"), nil
}

// FormatPersonalDigestText 生成仅含该成员个人消费/配额与共享池剩余水位的隐私日报（绝不泄露他人信息）。
func (n *Notifier) FormatPersonalDigestText(rep *guard.EvaluationReport, member storage.Member, nowUTC time.Time) string {
	dateStr := nowUTC.In(n.loc).Format("2006-01-02")
	// 隐私：个人简报的套餐标签只能来源于车队配置的静态元数据，
	// 绝不能使用 rep.ResolvedPlanName —— 它可能由团队聚合消费推算得出，
	// 从而在官方快照前泄露其他成员的消费下界。
	planSuffix := ""
	if configuredPlan := strings.TrimSpace(rep.Carpool.PlanName); configuredPlan != "" {
		planSuffix = fmt.Sprintf(" · ✦ <i>%s</i>", tgEsc(configuredPlan))
	}
	sections := make([]string, 0, 6)
	sections = append(sections, fmt.Sprintf("📬 <b>AGY Quota · 个人每日简报</b>\n车队 <b>%s</b>%s · 成员 <b>%s</b> · %s",
		tgEsc(rep.Carpool.Name), planSuffix, tgEsc(member.Name), dateStr))

	var targetEval *guard.MemberEvaluation
	for i := range rep.Members {
		if rep.Members[i].Member.ID == member.ID {
			targetEval = &rep.Members[i]
			break
		}
	}
	var expandableBlock string
	if targetEval != nil {
		sections = append(sections, tgRenderSpendCard("今日消费", targetEval.TotalSpent, targetEval.GeminiSpent, targetEval.ClaudeSpent, targetEval.TopModels))
		activeBlock, alertRulesBlock, expBlock := tgRenderMemberQuotaAndRules(targetEval)
		expandableBlock = expBlock
		if activeBlock != "" {
			sections = append(sections, activeBlock)
		}
		if alertRulesBlock != "" {
			sections = append(sections, alertRulesBlock)
		}
	}
	sections = append(sections, "🌊 <b>共享池剩余水位</b>\n"+
		tgRenderSharedPoolsCard(rep.Pools, rep.AllPoolSummaries, false, nowUTC, n.loc))
	if expandableBlock != "" {
		sections = append(sections, expandableBlock)
	}
	sections = append(sections, "<i>💡 发送 /me 查看详情 · /notify 管理个人推送</i>")
	return strings.Join(sections, "\n\n")
}

// SendPersonalDigests 向车队内开启个人日报且未静音的已绑定成员发送隐私个人日报（独立于团队日报开关）。
func (n *Notifier) SendPersonalDigests(ctx context.Context, carpoolID int64, nowUTC time.Time) {
	if ctx == nil || ctx.Err() != nil {
		return
	}
	cfg, err := n.store.GetTelegramConfigRawContext(ctx, carpoolID)
	if err != nil || !cfg.Enabled {
		return
	}
	tok := resolveEffectiveToken(cfg)
	if tok == "" {
		return
	}
	members, err := n.store.ListMembersContext(ctx, carpoolID)
	if err != nil || len(members) == 0 {
		return
	}
	var targets []storage.Member
	for _, m := range members {
		uid := strings.TrimSpace(m.TGUserID)
		if !m.Enabled || uid == "" || !m.TGNotifyDigest {
			continue
		}
		if strings.TrimSpace(m.TGMutedUntil) != "" {
			if until, pErr := time.Parse(time.RFC3339, strings.TrimSpace(m.TGMutedUntil)); pErr == nil && until.After(nowUTC) {
				continue
			}
		}
		targets = append(targets, m)
	}
	if len(targets) == 0 {
		return
	}
	rep, err := n.engine.EvaluateCarpoolContext(ctx, carpoolID, "today")
	if err != nil || rep == nil {
		return
	}
	dateStr := nowUTC.In(n.loc).Format("2006-01-02")
	for _, m := range targets {
		if ctx.Err() != nil {
			return
		}
		uid := strings.TrimSpace(m.TGUserID)
		text := n.FormatPersonalDigestText(rep, m, nowUTC)
		plainText := tgSanitizeAlertLog(text)
		ruleKey := fmt.Sprintf("personal_digest:%d:%s", m.ID, dateStr)
		claimID, claimed, cErr := n.store.TryClaimAlertEventContext(ctx, storage.AlertEvent{
			CarpoolID:  carpoolID,
			MemberID:   m.ID,
			RuleKey:    ruleKey,
			Severity:   "info",
			Title:      "个人每日简报",
			Message:    plainText,
			TargetChat: "dm:" + uid,
			SentAt:     nowUTC.Format(time.RFC3339Nano),
		}, nowUTC.Add(-20*time.Hour))
		if cErr != nil || !claimed {
			continue
		}
		if sErr := n.SendMessageContext(ctx, tok, uid, text); sErr != nil {
			relCtx, relCancel := context.WithTimeout(context.Background(), 3*time.Second)
			_ = n.store.ReleaseAlertClaimContext(relCtx, carpoolID, claimID)
			relCancel()
		}
	}
}

func (n *Notifier) checkDailyDigests(ctx context.Context, nowUTC time.Time) {
	if ctx.Err() != nil {
		return
	}
	cps, err := n.store.ListCarpoolsContext(ctx)
	if err != nil {
		return
	}
	localNow := nowUTC.In(n.loc)
	for _, cp := range cps {
		if ctx.Err() != nil {
			return
		}
		cfg, err := n.store.GetTelegramConfigRawContext(ctx, cp.ID)
		if err != nil || !cfg.Enabled {
			continue
		}
		if localNow.Hour() != cfg.DigestHour {
			continue
		}
		if cfg.DigestEnabled && cfg.NotifyDigestTarget != "none" {
			_ = n.SendDigest(ctx, cp.ID, false)
		}
		if resolveEffectiveToken(cfg) != "" {
			n.SendPersonalDigests(ctx, cp.ID, nowUTC)
		}
	}
}

func (n *Notifier) SendMessageContext(ctx context.Context, botToken, chatID, text string) error {
	return n.SendMessageWithMarkupContext(ctx, botToken, chatID, text, nil)
}

func (n *Notifier) SendMessageWithMarkupContext(ctx context.Context, botToken, chatID, text string, replyMarkup any) error {
	if ctx == nil {
		return errors.New("缺少请求上下文")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	status, rawBody, err := n.postSendMessageWithMarkup(ctx, botToken, chatID, text, "HTML", replyMarkup)
	if err != nil {
		return err
	}
	if status == http.StatusOK {
		return nil
	}
	if status == http.StatusBadRequest && strings.Contains(strings.ToLower(rawBody), "parse entities") {
		plain := tgStripHTML(text)
		status2, rawBody2, err2 := n.postSendMessageWithMarkup(ctx, botToken, chatID, plain, "", replyMarkup)
		if err2 != nil {
			return err2
		}
		if status2 == http.StatusOK {
			return nil
		}
		return redactTokenError(fmt.Errorf("Telegram API 错误 (%d): %s", status2, strings.TrimSpace(rawBody2)), botToken)
	}
	return redactTokenError(fmt.Errorf("Telegram API 错误 (%d): %s", status, strings.TrimSpace(rawBody)), botToken)
}

func (n *Notifier) postSendMessageWithMarkup(ctx context.Context, botToken, chatID, text, parseMode string, replyMarkup any) (int, string, error) {
	url := fmt.Sprintf("%s/bot%s/sendMessage", n.apiBase, botToken)
	payload := map[string]any{
		"chat_id":                  chatID,
		"text":                     text,
		"disable_web_page_preview": true,
	}
	if parseMode != "" {
		payload["parse_mode"] = parseMode
	}
	if replyMarkup != nil {
		payload["reply_markup"] = replyMarkup
	}
	body, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return 0, "", redactTokenError(err, botToken)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := n.httpClient.Do(req)
	if err != nil {
		return 0, "", redactTokenError(err, botToken)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return resp.StatusCode, "", nil
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	return resp.StatusCode, string(raw), nil
}

func (n *Notifier) answerCallbackQuery(ctx context.Context, botToken, callbackID, text string) error {
	url := fmt.Sprintf("%s/bot%s/answerCallbackQuery", n.apiBase, botToken)
	payload := map[string]any{
		"callback_query_id": callbackID,
	}
	if strings.TrimSpace(text) != "" {
		payload["text"] = text
	}
	body, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return redactTokenError(err, botToken)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := n.httpClient.Do(req)
	if err != nil {
		return redactTokenError(err, botToken)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	return nil
}

func (n *Notifier) editMessageText(ctx context.Context, botToken, chatID string, messageID int64, text string, replyMarkup any) error {
	status, rawBody, err := n.postEditMessageText(ctx, botToken, chatID, messageID, text, "HTML", replyMarkup)
	if err != nil {
		return err
	}
	if status == http.StatusOK {
		return nil
	}
	if status == http.StatusBadRequest && strings.Contains(strings.ToLower(rawBody), "message is not modified") {
		return nil
	}
	if status == http.StatusBadRequest && strings.Contains(strings.ToLower(rawBody), "parse entities") {
		plain := tgStripHTML(text)
		status2, rawBody2, err2 := n.postEditMessageText(ctx, botToken, chatID, messageID, plain, "", replyMarkup)
		if err2 != nil {
			return err2
		}
		if status2 == http.StatusOK {
			return nil
		}
		return redactTokenError(fmt.Errorf("editMessageText error (%d): %s", status2, strings.TrimSpace(rawBody2)), botToken)
	}
	return redactTokenError(fmt.Errorf("editMessageText error (%d): %s", status, strings.TrimSpace(rawBody)), botToken)
}

func (n *Notifier) postEditMessageText(ctx context.Context, botToken, chatID string, messageID int64, text, parseMode string, replyMarkup any) (int, string, error) {
	url := fmt.Sprintf("%s/bot%s/editMessageText", n.apiBase, botToken)
	payload := map[string]any{
		"chat_id":                  chatID,
		"message_id":               messageID,
		"text":                     text,
		"disable_web_page_preview": true,
	}
	if parseMode != "" {
		payload["parse_mode"] = parseMode
	}
	if replyMarkup != nil {
		payload["reply_markup"] = replyMarkup
	}
	body, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return 0, "", redactTokenError(err, botToken)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := n.httpClient.Do(req)
	if err != nil {
		return 0, "", redactTokenError(err, botToken)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return resp.StatusCode, "", nil
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	return resp.StatusCode, string(raw), nil
}

type tgUpdateResponse struct {
	OK     bool       `json:"ok"`
	Result []tgUpdate `json:"result"`
}

type tgUpdate struct {
	UpdateID      int64            `json:"update_id"`
	Message       *tgMessage       `json:"message"`
	CallbackQuery *tgCallbackQuery `json:"callback_query"`
}

type tgCallbackQuery struct {
	ID   string `json:"id"`
	From struct {
		ID int64 `json:"id"`
	} `json:"from"`
	Message *tgMessage `json:"message"`
	Data    string     `json:"data"`
}

type tgMessage struct {
	MessageID int64 `json:"message_id"`
	Chat      struct {
		ID   int64  `json:"id"`
		Type string `json:"type"` // private | group | supergroup | channel
	} `json:"chat"`
	From struct {
		ID int64 `json:"id"`
	} `json:"from"`
	Text string `json:"text"`
}

func (n *Notifier) runPoller(ctx context.Context, botToken string, done chan struct{}) {
	defer func() {
		close(done)
		n.mu.Lock()
		if cur, ok := n.pollers[botToken]; ok && cur.done == done {
			delete(n.pollers, botToken)
		}
		n.mu.Unlock()
		n.Reload()
	}()

	var offset int64
	for {
		select {
		case <-ctx.Done():
			return
		default:
		}
		updates, err := n.getUpdates(ctx, botToken, offset)
		if err != nil {
			select {
			case <-ctx.Done():
				return
			case <-time.After(5 * time.Second):
			}
			continue
		}
		for _, u := range updates {
			if ctx.Err() != nil {
				return
			}
			if u.UpdateID >= offset {
				offset = u.UpdateID + 1
			}
			if u.Message != nil && strings.HasPrefix(strings.TrimSpace(u.Message.Text), "/") {
				n.handleCommand(ctx, botToken, u.Message)
			} else if u.CallbackQuery != nil {
				n.HandleCallbackQuery(ctx, botToken, u.CallbackQuery)
			}
		}
	}
}

func (n *Notifier) getUpdates(ctx context.Context, botToken string, offset int64) ([]tgUpdate, error) {
	url := fmt.Sprintf("%s/bot%s/getUpdates?timeout=25&offset=%d", n.apiBase, botToken, offset)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, redactTokenError(err, botToken)
	}
	resp, err := n.httpClient.Do(req)
	if err != nil {
		return nil, redactTokenError(err, botToken)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("getUpdates status %d", resp.StatusCode)
	}
	var parsed tgUpdateResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&parsed); err != nil {
		return nil, redactTokenError(err, botToken)
	}
	return parsed.Result, nil
}

// resolveAuthorizedCarpool 严格按 Chat.Type 限制回复受众并隔离跨车队权限：
// 1. 仅保留 enabled=true 且有效 bot_token 匹配当前接收 Bot 的车队；
// 2. 非私聊（group/supergroup/channel）严格仅允许 chatID == GroupChatID 或 chatID == AdminChatID，绝不按 fromID 跨群回复；
// 3. 私聊（chatType == "private"）才允许按 fromID 匹配已启用成员进行路由；
// 4. 先授权再应用 nameHint 过滤；0 命中或 >1 歧义命中一律拒绝。
func (n *Notifier) resolveAuthorizedCarpool(ctx context.Context, botToken, chatID, chatType, fromID, nameHint string) (*storage.Carpool, *storage.TelegramConfig, *storage.Member, string) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, nil, "请求已取消。"
	}
	if strings.TrimSpace(botToken) == "" {
		return nil, nil, nil, "无效的 Bot 凭据。"
	}
	cps, err := n.store.ListCarpoolsContext(ctx)
	if err != nil || len(cps) == 0 {
		return nil, nil, nil, "当前无可用车队。"
	}

	isPrivate := strings.EqualFold(strings.TrimSpace(chatType), "private")

	type candidate struct {
		cp     storage.Carpool
		cfg    *storage.TelegramConfig
		member *storage.Member
	}
	var authorized []candidate
	for _, cp := range cps {
		cfg, err := n.store.GetTelegramConfigRawContext(ctx, cp.ID)
		if err != nil || !cfg.Enabled {
			continue
		}
		if resolveEffectiveToken(cfg) != botToken {
			continue
		}
		chatMatched := chatID != "" && (chatID == strings.TrimSpace(cfg.GroupChatID) || chatID == strings.TrimSpace(cfg.AdminChatID))
		var boundMember *storage.Member
		if fromID != "" {
			if m, mErr := n.store.FindMemberByTGUserIDContext(ctx, cp.ID, fromID); mErr == nil && m != nil && m.Enabled {
				boundMember = m
			}
		}
		if isPrivate {
			if chatMatched || boundMember != nil {
				authorized = append(authorized, candidate{cp: cp, cfg: cfg, member: boundMember})
			}
		} else {
			// 非私聊（group/supergroup/channel）：必须当前群组本身已绑定该车队，严禁凭发送者私权跨群泄露数据
			if chatMatched {
				authorized = append(authorized, candidate{cp: cp, cfg: cfg, member: boundMember})
			}
		}
	}

	if len(authorized) == 0 {
		return nil, nil, nil, "无权访问：当前群组或 Telegram 账号未绑定到该 Bot 下的任何已启用车队。"
	}

	hint := strings.TrimSpace(nameHint)
	if hint != "" {
		var filtered []candidate
		for _, c := range authorized {
			if strings.EqualFold(c.cp.Name, hint) {
				filtered = append(filtered, c)
			}
		}
		if len(filtered) == 0 {
			return nil, nil, nil, "未在你已授权的车队中找到名为「" + hint + "」的车队。"
		}
		authorized = filtered
	}

	if len(authorized) > 1 {
		names := make([]string, 0, len(authorized))
		for _, c := range authorized {
			names = append(names, c.cp.Name)
		}
		return nil, nil, nil, "你已授权多个车队，请在指令后指定车队名：" + strings.Join(names, " / ")
	}

	sel := authorized[0]
	return &sel.cp, sel.cfg, sel.member, ""
}

func (n *Notifier) checkBindRateLimit(fromID string) bool {
	if fromID == "" {
		return true
	}
	now := time.Now().UTC()
	n.mu.Lock()
	defer n.mu.Unlock()
	e, ok := n.bindFails[fromID]
	if !ok || !e.resetAt.After(now) {
		return true
	}
	return e.count < bindMaxFailures
}

func (n *Notifier) recordBindFailure(fromID string) {
	if fromID == "" {
		return
	}
	now := time.Now().UTC()
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.bindFails == nil {
		n.bindFails = make(map[string]*bindFailEntry)
	}
	e, ok := n.bindFails[fromID]
	if !ok || !e.resetAt.After(now) {
		n.bindFails[fromID] = &bindFailEntry{count: 1, resetAt: now.Add(bindFailWindow)}
		return
	}
	e.count++
}

func (n *Notifier) clearBindFailure(fromID string) {
	if fromID == "" {
		return
	}
	n.mu.Lock()
	delete(n.bindFails, fromID)
	n.mu.Unlock()
}

func (n *Notifier) listEnabledCarpoolIDsForBot(ctx context.Context, botToken string) []int64 {
	if strings.TrimSpace(botToken) == "" {
		return nil
	}
	cps, err := n.store.ListCarpoolsContext(ctx)
	if err != nil {
		return nil
	}
	var ids []int64
	for _, cp := range cps {
		cfg, cErr := n.store.GetTelegramConfigRawContext(ctx, cp.ID)
		if cErr != nil || !cfg.Enabled {
			continue
		}
		if resolveEffectiveToken(cfg) == botToken {
			ids = append(ids, cp.ID)
		}
	}
	return ids
}

func tgSwitchLabel(on bool) string {
	if on {
		return "✅ 开启"
	}
	return "⏸ 关闭"
}

func (n *Notifier) formatNotifyPanel(cp *storage.Carpool, m *storage.Member, nowUTC time.Time) (string, map[string]any) {
	muteText := "未静音"
	if strings.TrimSpace(m.TGMutedUntil) != "" {
		if until, err := time.Parse(time.RFC3339, strings.TrimSpace(m.TGMutedUntil)); err == nil && until.After(nowUTC) {
			muteText = "静音至 " + until.In(n.loc).Format("01-02 15:04")
		}
	}
	text := strings.Join([]string{
		fmt.Sprintf("🔔 <b>个人 Telegram 推送设置</b>"),
		fmt.Sprintf("车队：<code>%s</code> · 成员：<b>%s</b>", tgEsc(cp.Name), tgEsc(m.Name)),
		"<blockquote>",
		fmt.Sprintf("• 个人告警（配额/规则/离线）：%s", tgSwitchLabel(m.TGNotifyAlerts)),
		fmt.Sprintf("• 个人每日简报（仅含个人数据）：%s", tgSwitchLabel(m.TGNotifyDigest)),
		fmt.Sprintf("• 共享池低水位预警：%s", tgSwitchLabel(m.TGNotifyPoolLow)),
		fmt.Sprintf("• 个人静音状态：<code>%s</code>", tgEsc(muteText)),
		"</blockquote>",
		"<i>点击下方按钮即时切换，也可使用 /notify alerts|digest|pool on|off 或 /notify mute 2h|off</i>",
	}, "\n")

	alertsBtn := "个人告警: 关"
	if m.TGNotifyAlerts {
		alertsBtn = "个人告警: 开"
	}
	digestBtn := "个人日报: 关"
	if m.TGNotifyDigest {
		digestBtn = "个人日报: 开"
	}
	poolBtn := "池低水位: 关"
	if m.TGNotifyPoolLow {
		poolBtn = "池低水位: 开"
	}
	markup := map[string]any{
		"inline_keyboard": [][]map[string]string{
			{
				{"text": alertsBtn, "callback_data": fmt.Sprintf("cb_n:%d:alerts", cp.ID)},
				{"text": digestBtn, "callback_data": fmt.Sprintf("cb_n:%d:digest", cp.ID)},
			},
			{
				{"text": poolBtn, "callback_data": fmt.Sprintf("cb_n:%d:pool", cp.ID)},
				{"text": "静音 2h", "callback_data": fmt.Sprintf("cb_n:%d:mute2h", cp.ID)},
				{"text": "解除静音", "callback_data": fmt.Sprintf("cb_n:%d:unmute", cp.ID)},
			},
		},
	}
	return text, markup
}

func (n *Notifier) handleCommandWithMarkup(ctx context.Context, botToken, chatID, chatType, fromID, rawText string) (string, any) {
	if ctx == nil || ctx.Err() != nil {
		return "", nil
	}
	fields := strings.Fields(strings.TrimSpace(rawText))
	if len(fields) == 0 {
		return "", nil
	}
	cmd := strings.ToLower(fields[0])
	if idx := strings.IndexByte(cmd, '@'); idx > 0 {
		cmd = cmd[:idx]
	}
	args := fields[1:]
	isPrivate := strings.EqualFold(strings.TrimSpace(chatType), "private")

	// Deep-link /start bind_<token>
	if cmd == "/start" && len(args) == 1 && strings.HasPrefix(args[0], "bind_") {
		tok := strings.TrimSpace(strings.TrimPrefix(args[0], "bind_"))
		if !isPrivate {
			return "出于隐私保护，请在私聊中使用绑定指令。", nil
		}
		return n.handleBindToken(ctx, botToken, fromID, tok)
	}

	switch cmd {
	case "/help", "/start":
		return strings.Join([]string{
			"📖 <b>AGY Quota · 指令手册</b>",
			"<blockquote>",
			"• <code>/bind &lt;绑定码&gt;</code> — 私聊使用客户端生成的一次性绑定码绑定/换绑",
			"• <code>/bind &lt;拼车码&gt; &lt;邮箱&gt;</code> — 私聊首次自助绑定个人推送",
			"• <code>/unbind [车队名]</code> — 私聊解绑个人推送",
			"• <code>/notify [alerts|digest|pool on|off | mute 30m|2h|24h|off] [车队名]</code> — 管理个人推送开关",
			"• <code>/status [车队名]</code> — 双池 5h/7d/30d 水位、重置倒计时与规则状态",
			"• <code>/me [车队名]</code> — 查看个人绑定额度与规则进度",
			"• <code>/members [车队名]</code> — 查看成员在线状态与设备数",
			"• <code>/official &lt;g|c&gt; &lt;5h|7d&gt; &lt;0-100&gt; [车队名]</code> — 录入官方剩余%",
			"• <code>/digest [车队名]</code> — 获取今日汇总简报",
			"• <code>/mute &lt;30m|2h|24h|off&gt; [车队名]</code> — 管理员静音控制",
			"</blockquote>",
		}, "\n"), nil

	case "/bind":
		if !isPrivate {
			return "出于隐私保护，请私聊 Bot 发送 /bind 指令进行绑定。", nil
		}
		if len(args) == 1 {
			return n.handleBindToken(ctx, botToken, fromID, args[0])
		}
		if len(args) == 2 {
			if !n.checkBindRateLimit(fromID) {
				return "失败次数过多，请 15 分钟后再试或使用客户端生成的一次性绑定码。", nil
			}
			allowedIDs := n.listEnabledCarpoolIDsForBot(ctx, botToken)
			cp, m, already, err := n.store.BindMemberTGByCarpoolCodeContext(ctx, args[0], args[1], allowedIDs, fromID)
			if err != nil {
				n.recordBindFailure(fromID)
				return "绑定失败: " + tgEsc(err.Error()), nil
			}
			n.clearBindFailure(fromID)
			panelText, markup := n.formatNotifyPanel(cp, m, time.Now().UTC())
			prefix := "✅ <b>绑定成功</b>\n"
			if already {
				prefix = "ℹ️ <b>你已绑定该成员</b>\n"
			}
			return prefix + panelText, markup
		}
		return "用法：\n• <code>/bind &lt;一次性绑定码&gt;</code>\n• <code>/bind &lt;拼车码&gt; &lt;邮箱&gt;</code>", nil

	case "/unbind":
		if !isPrivate {
			return "出于隐私保护，请私聊 Bot 发送 /unbind 解绑。", nil
		}
		cp, _, member, errMsg := n.resolveAuthorizedCarpool(ctx, botToken, chatID, chatType, fromID, strings.Join(args, " "))
		if errMsg != "" {
			return tgEsc(errMsg), nil
		}
		if member == nil {
			return "你的 Telegram 账号尚未绑定该车队的任何成员。", nil
		}
		if err := n.store.UnbindMemberTGContext(ctx, cp.ID, member.ID); err != nil {
			return "解绑失败: " + tgEsc(err.Error()), nil
		}
		return fmt.Sprintf("✅ <b>已解除个人推送绑定</b>\n车队：<code>%s</code> · 成员：<b>%s</b>\n已停止向你推送个人告警与个人日报。",
			tgEsc(cp.Name), tgEsc(member.Name)), nil

	case "/notify":
		if !isPrivate {
			return "出于隐私保护，请私聊 Bot 使用 /notify 管理个人推送。", nil
		}
		if len(args) >= 2 {
			sub := strings.ToLower(args[0])
			val := strings.ToLower(args[1])
			nameHint := strings.Join(args[2:], " ")
			if sub == "alerts" || sub == "digest" || sub == "pool" || sub == "mute" {
				cp, _, member, errMsg := n.resolveAuthorizedCarpool(ctx, botToken, chatID, chatType, fromID, nameHint)
				if errMsg != "" {
					return tgEsc(errMsg), nil
				}
				if member == nil {
					return "你的 Telegram 账号尚未绑定该车队的已启用成员，请先发送 /bind 绑定。", nil
				}
				a, d, p := member.TGNotifyAlerts, member.TGNotifyDigest, member.TGNotifyPoolLow
				var mutePtr *string
				switch sub {
				case "alerts":
					if val != "on" && val != "off" {
						return "参数仅支持 on 或 off。", nil
					}
					a = val == "on"
				case "digest":
					if val != "on" && val != "off" {
						return "参数仅支持 on 或 off。", nil
					}
					d = val == "on"
				case "pool":
					if val != "on" && val != "off" {
						return "参数仅支持 on 或 off。", nil
					}
					p = val == "on"
				case "mute":
					nowUTC := time.Now().UTC()
					switch val {
					case "off":
						empty := ""
						mutePtr = &empty
					case "30m":
						s := nowUTC.Add(30 * time.Minute).Format(time.RFC3339)
						mutePtr = &s
					case "2h":
						s := nowUTC.Add(2 * time.Hour).Format(time.RFC3339)
						mutePtr = &s
					case "24h":
						s := nowUTC.Add(24 * time.Hour).Format(time.RFC3339)
						mutePtr = &s
					default:
						return "静音时长仅支持：30m / 2h / 24h / off。", nil
					}
				}
				updated, err := n.store.UpdateMemberTGPrefsContext(ctx, cp.ID, member.ID, a, d, p, mutePtr)
				if err != nil {
					return "更新偏好失败: " + tgEsc(err.Error()), nil
				}
				return n.formatNotifyPanel(cp, updated, time.Now().UTC())
			}
		}
		cp, _, member, errMsg := n.resolveAuthorizedCarpool(ctx, botToken, chatID, chatType, fromID, strings.Join(args, " "))
		if errMsg != "" {
			return tgEsc(errMsg), nil
		}
		if member == nil {
			return "你的 Telegram 账号尚未绑定该车队的已启用成员，请先发送 /bind 绑定。", nil
		}
		return n.formatNotifyPanel(cp, member, time.Now().UTC())

	default:
		return n.handleLegacyCommandText(ctx, botToken, chatID, chatType, fromID, cmd, args, isPrivate), nil
	}
}

func (n *Notifier) handleBindToken(ctx context.Context, botToken, fromID, rawToken string) (string, any) {
	if !n.checkBindRateLimit(fromID) {
		return "失败次数过多，请 15 分钟后再试。", nil
	}
	allowedIDs := n.listEnabledCarpoolIDsForBot(ctx, botToken)
	cp, m, err := n.store.ConsumeTGBindTokenContext(ctx, rawToken, allowedIDs, fromID)
	if err != nil {
		n.recordBindFailure(fromID)
		return "绑定失败: " + tgEsc(err.Error()), nil
	}
	n.clearBindFailure(fromID)
	panelText, markup := n.formatNotifyPanel(cp, m, time.Now().UTC())
	return "✅ <b>绑定成功</b>\n" + panelText, markup
}

// HandleCallbackQuery 处理 /notify 内联按钮回调（严格校验私聊、fromID==chatID、Bot 归属与成员绑定）。
func (n *Notifier) HandleCallbackQuery(ctx context.Context, botToken string, cb *tgCallbackQuery) {
	if ctx == nil || ctx.Err() != nil || cb == nil || cb.Message == nil {
		return
	}
	chatID := strconv.FormatInt(cb.Message.Chat.ID, 10)
	fromID := strconv.FormatInt(cb.From.ID, 10)
	if !strings.EqualFold(strings.TrimSpace(cb.Message.Chat.Type), "private") || chatID == "" || chatID != fromID {
		_ = n.answerCallbackQuery(ctx, botToken, cb.ID, "无权操作")
		return
	}
	parts := strings.Split(strings.TrimSpace(cb.Data), ":")
	if len(parts) != 3 || parts[0] != "cb_n" {
		_ = n.answerCallbackQuery(ctx, botToken, cb.ID, "无效操作")
		return
	}
	cpID, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || cpID <= 0 {
		_ = n.answerCallbackQuery(ctx, botToken, cb.ID, "无效车队")
		return
	}
	action := parts[2]
	if action != "alerts" && action != "digest" && action != "pool" && action != "mute2h" && action != "unmute" {
		_ = n.answerCallbackQuery(ctx, botToken, cb.ID, "不支持的开关")
		return
	}
	cfg, err := n.store.GetTelegramConfigRawContext(ctx, cpID)
	if err != nil || !cfg.Enabled || resolveEffectiveToken(cfg) != botToken {
		_ = n.answerCallbackQuery(ctx, botToken, cb.ID, "无权访问该车队")
		return
	}
	cp, err := n.store.GetCarpoolByIDContext(ctx, cpID)
	if err != nil || cp == nil {
		_ = n.answerCallbackQuery(ctx, botToken, cb.ID, "车队不存在")
		return
	}
	member, err := n.store.FindMemberByTGUserIDContext(ctx, cpID, fromID)
	if err != nil || member == nil || !member.Enabled {
		_ = n.answerCallbackQuery(ctx, botToken, cb.ID, "账号未绑定或已禁用")
		return
	}
	a, d, p := member.TGNotifyAlerts, member.TGNotifyDigest, member.TGNotifyPoolLow
	var mutePtr *string
	toastMsg := "已更新"
	switch action {
	case "alerts":
		a = !a
		toastMsg = "个人告警已" + map[bool]string{true: "开启", false: "关闭"}[a]
	case "digest":
		d = !d
		toastMsg = "个人日报已" + map[bool]string{true: "开启", false: "关闭"}[d]
	case "pool":
		p = !p
		toastMsg = "池低水位预警已" + map[bool]string{true: "开启", false: "关闭"}[p]
	case "mute2h":
		s := time.Now().UTC().Add(2 * time.Hour).Format(time.RFC3339)
		mutePtr = &s
		toastMsg = "已静音 2 小时"
	case "unmute":
		empty := ""
		mutePtr = &empty
		toastMsg = "已解除个人静音"
	}
	updated, err := n.store.UpdateMemberTGPrefsContext(ctx, cpID, member.ID, a, d, p, mutePtr)
	if err != nil {
		_ = n.answerCallbackQuery(ctx, botToken, cb.ID, "保存失败")
		return
	}
	panelText, markup := n.formatNotifyPanel(cp, updated, time.Now().UTC())
	_ = n.answerCallbackQuery(ctx, botToken, cb.ID, toastMsg)
	_ = n.editMessageText(ctx, botToken, chatID, cb.Message.MessageID, panelText, markup)
}

// HandleCommandText 处理单条 Telegram 指令（带上下文与 chatType）。
func (n *Notifier) HandleCommandText(ctx context.Context, botToken, chatID, chatType, fromID, rawText string) string {
	txt, _ := n.handleCommandWithMarkup(ctx, botToken, chatID, chatType, fromID, rawText)
	return txt
}

func (n *Notifier) handleLegacyCommandText(ctx context.Context, botToken, chatID, chatType, fromID, cmd string, args []string, isPrivate bool) string {
	switch cmd {

	case "/status":
		cp, _, _, errMsg := n.resolveAuthorizedCarpool(ctx, botToken, chatID, chatType, fromID, strings.Join(args, " "))
		if errMsg != "" {
			return tgEsc(errMsg)
		}
		rep, err := n.engine.EvaluateCarpoolContext(ctx, cp.ID, "7d")
		if err != nil {
			return "获取状态失败: " + tgEsc(err.Error())
		}
		nowUTC := time.Now().UTC()
		if evalT, pErr := time.Parse(time.RFC3339Nano, rep.EvaluatedAt); pErr == nil {
			nowUTC = evalT.UTC()
		}
		var b strings.Builder
		planSuffix := ""
		if strings.TrimSpace(rep.ResolvedPlanName) != "" {
			planSuffix = fmt.Sprintf(" · ✦ <i>%s</i>", tgEsc(strings.TrimSpace(rep.ResolvedPlanName)))
		}
		b.WriteString(fmt.Sprintf("📈 <b>AGY Quota · 实时水位</b>\n车队 <b>%s</b>%s\n\n", tgEsc(cp.Name), planSuffix))
		b.WriteString("🌊 <b>双池实时水位</b>\n" + tgRenderStatusPoolsCard(rep.AllPoolSummaries, nowUTC, n.loc))

		onlineCount := 0
		total7d := 0.0
		totalRules := 0
		type abnormalRule struct {
			memberName string
			rs         guard.RuleStatus
		}
		var abnormalRules []abnormalRule
		for _, m := range rep.Members {
			if m.Online {
				onlineCount++
			}
			total7d += m.TotalSpent
			for _, rs := range m.RuleStatuses {
				totalRules++
				switch strings.ToLower(strings.TrimSpace(rs.Status)) {
				case "warn", "critical":
					abnormalRules = append(abnormalRules, abnormalRule{memberName: m.Member.Name, rs: rs})
				}
			}
		}
		b.WriteString(fmt.Sprintf("\n\n👥 <b>成员状态</b> · %d/%d 在线 · 7d 合计 <b>%s</b>",
			onlineCount, len(rep.Members), tgFormatUSD(total7d)))

		if len(abnormalRules) > 0 {
			b.WriteString("\n🛡️ <b>风控预警</b>\n<blockquote>")
			for i, a := range abnormalRules {
				if i > 0 {
					b.WriteString("\n")
				}
				rIcon, rLabel := tgRuleStatusMeta(a.rs.Status)
				b.WriteString(fmt.Sprintf("%s <b>%s</b> · %s <b>%.1f%%</b>（%s）",
					rIcon, tgEsc(a.memberName), tgEsc(a.rs.Name), a.rs.UsedPct, rLabel))
			}
			b.WriteString("</blockquote>")
		}

		switch {
		case len(rep.Members) == 0:
			b.WriteString("\n<blockquote>• 暂无成员记录</blockquote>")
		case len(rep.Members) <= 2 && totalRules == 0:
			b.WriteString("\n<blockquote>")
			for _, m := range rep.Members {
				b.WriteString(fmt.Sprintf("\n• <b>%s</b> (%s) · <b>%s</b>",
					tgEsc(m.Member.Name), tgOnlineBadge(m.Member.LastHeartbeatAt, nowUTC), tgFormatUSD(m.TotalSpent)))
			}
			b.WriteString("\n</blockquote>")
		default:
			b.WriteString("\n📎 <b>成员消耗与规则明细</b> <i>（点击展开）</i>\n<blockquote expandable>")
			if len(abnormalRules) == 0 {
				b.WriteString(fmt.Sprintf("\n风控状态：✅ 全部正常 · 点击查看 %d 位成员详情", len(rep.Members)))
			} else {
				b.WriteString(fmt.Sprintf("\n存在 %d 项风控预警 · 点击查看 %d 位成员详情", len(abnormalRules), len(rep.Members)))
			}
			b.WriteString("\n" + tgDivider)
			for _, m := range rep.Members {
				b.WriteString(fmt.Sprintf("\n• <b>%s</b> (%s) · <b>%s</b>",
					tgEsc(m.Member.Name), tgOnlineBadge(m.Member.LastHeartbeatAt, nowUTC), tgFormatUSD(m.TotalSpent)))
				for _, rs := range m.RuleStatuses {
					switch strings.ToLower(strings.TrimSpace(rs.Status)) {
					case "warn", "critical":
						// 已在顶部 🛡️ 风控预警 区块展示，避免折叠区重复。
						continue
					}
					rIcon, rLabel := tgRuleStatusMeta(rs.Status)
					b.WriteString(fmt.Sprintf("\n   %s %s · %.1f%%（%s）", rIcon, tgEsc(rs.Name), rs.UsedPct, rLabel))
				}
			}
			b.WriteString("</blockquote>")
		}
		b.WriteString("\n<i>💡 发送 /me 查看个人额度 · /digest 获取今日简报</i>")
		return b.String()

	case "/me":
		cp, _, member, errMsg := n.resolveAuthorizedCarpool(ctx, botToken, chatID, chatType, fromID, strings.Join(args, " "))
		if errMsg != "" {
			return tgEsc(errMsg)
		}
		if member == nil {
			return "你的 Telegram ID (" + tgEsc(fromID) + ") 尚未绑定到该车队的已启用成员。"
		}
		rep, err := n.engine.EvaluateCarpoolContext(ctx, cp.ID, "7d")
		if err != nil {
			return "评估失败: " + tgEsc(err.Error())
		}
		nowUTC := time.Now().UTC()
		if evalT, pErr := time.Parse(time.RFC3339Nano, rep.EvaluatedAt); pErr == nil {
			nowUTC = evalT.UTC()
		}
		for i := range rep.Members {
			me := &rep.Members[i]
			if me.Member.ID != member.ID {
				continue
			}
			sections := make([]string, 0, 5)
			sections = append(sections, fmt.Sprintf("👤 <b>AGY Quota · 个人额度</b>\n成员 <b>%s</b> · 车队 <b>%s</b> · %s",
				tgEsc(member.Name), tgEsc(cp.Name), tgOnlineBadge(member.LastHeartbeatAt, nowUTC)))
			sections = append(sections, tgRenderSpendCard("近 7 日消费", me.TotalSpent, me.GeminiSpent, me.ClaudeSpent, me.TopModels))
			activeBlock, alertRulesBlock, expandableBlock := tgRenderMemberQuotaAndRules(me)
			if activeBlock != "" {
				sections = append(sections, activeBlock)
			}
			if alertRulesBlock != "" {
				sections = append(sections, alertRulesBlock)
			}
			if expandableBlock != "" {
				sections = append(sections, expandableBlock)
			}
			sections = append(sections, "<i>💡 发送 /status 查看共享池水位 · /notify 管理个人推送</i>")
			return strings.Join(sections, "\n\n")
		}
		return "未找到成员统计数据。"

	case "/members":
		cp, _, _, errMsg := n.resolveAuthorizedCarpool(ctx, botToken, chatID, chatType, fromID, strings.Join(args, " "))
		if errMsg != "" {
			return tgEsc(errMsg)
		}
		members, err := n.store.ListMembersContext(ctx, cp.ID)
		if err != nil {
			return "读取成员失败: " + tgEsc(err.Error())
		}
		nowUTC := time.Now().UTC()
		var b strings.Builder
		b.WriteString(fmt.Sprintf("👥 <b>%s · 成员列表 (%d)</b>\n<blockquote>", tgEsc(cp.Name), len(members)))
		for _, m := range members {
			b.WriteString(fmt.Sprintf("• <b>%s</b> (<code>%s</code>)\n   %s · 设备 %d · 匹配 %s\n",
				tgEsc(m.Name), tgEsc(m.Email), tgOnlineBadge(m.LastHeartbeatAt, nowUTC), m.DeviceCount, tgEsc(m.AccountMatchStatus)))
		}
		b.WriteString("</blockquote>")
		return b.String()

	case "/official":
		if len(args) < 3 {
			return "用法: <code>/official &lt;g|c&gt; &lt;5h|7d&gt; &lt;0-100&gt; [车队名]</code>"
		}
		poolArg := strings.ToLower(args[0])
		winArg := strings.ToLower(args[1])
		pct, err := strconv.ParseFloat(args[2], 64)
		if err != nil || pct < 0 || pct > 100 {
			return "剩余百分比需为 0–100 之间的数字。"
		}
		var bucket string
		switch {
		case (poolArg == "gemini" || poolArg == "g") && winArg == "5h":
			bucket = "gemini-5h"
		case (poolArg == "gemini" || poolArg == "g") && winArg == "7d":
			bucket = "gemini-weekly"
		case (poolArg == "c" || poolArg == "3p" || poolArg == "claude" || poolArg == "claude_gpt") && winArg == "5h":
			bucket = "3p-5h"
		case (poolArg == "c" || poolArg == "3p" || poolArg == "claude" || poolArg == "claude_gpt") && winArg == "7d":
			bucket = "3p-weekly"
		default:
			return "参数无效，池子支持 g/c（兼容 gemini/claude/3p），窗口支持 5h/7d。"
		}
		cp, cfg, member, errMsg := n.resolveAuthorizedCarpool(ctx, botToken, chatID, chatType, fromID, strings.Join(args[3:], " "))
		if errMsg != "" {
			return tgEsc(errMsg)
		}
		authorizedWriter := (chatID != "" && (chatID == strings.TrimSpace(cfg.AdminChatID) || chatID == strings.TrimSpace(cfg.GroupChatID))) ||
			(isPrivate && member != nil && member.Enabled)
		if !authorizedWriter {
			return "无权录入该车队官方余量。"
		}
		if ctx.Err() != nil {
			return ""
		}
		var reporterID int64
		if member != nil {
			reporterID = member.ID
		}
		if err := n.store.UpsertQuotaSnapshotContext(ctx, cp.ID, scanner.OfficialQuotaRecord{
			BucketID:          bucket,
			RemainingFraction: pct / 100.0,
			ObservedAt:        time.Now().UTC().Format(time.RFC3339Nano),
		}, storage.QuotaSourceTG, reporterID); err != nil {
			return "写入快照失败: " + tgEsc(err.Error())
		}
		if n.engine != nil {
			n.engine.TriggerAsyncCheck(cp.ID)
		}
		return fmt.Sprintf("✅ <b>已录入官方余量</b>\n车队：<code>%s</code>\n<blockquote>桶位：<code>%s</code>\n官方剩余：<b>%.1f%%</b> <code>%s</code>\n来源：<code>tg</code> · 已触发额度评估</blockquote>",
			tgEsc(cp.Name), tgEsc(bucket), pct, tgProgressBar(pct, 10))

	case "/digest":
		cp, _, _, errMsg := n.resolveAuthorizedCarpool(ctx, botToken, chatID, chatType, fromID, strings.Join(args, " "))
		if errMsg != "" {
			return tgEsc(errMsg)
		}
		txt, err := n.FormatDigestTextContext(ctx, cp.ID)
		if err != nil {
			return "生成日报失败: " + tgEsc(err.Error())
		}
		return txt

	case "/mute":
		if len(args) < 1 {
			return "用法: <code>/mute &lt;30m|2h|24h|off&gt; [车队名]</code>"
		}
		cp, cfg, member, errMsg := n.resolveAuthorizedCarpool(ctx, botToken, chatID, chatType, fromID, strings.Join(args[1:], " "))
		if errMsg != "" {
			return tgEsc(errMsg)
		}
		isAdmin := (chatID != "" && chatID == strings.TrimSpace(cfg.AdminChatID)) ||
			(fromID != "" && fromID == strings.TrimSpace(cfg.AdminChatID)) ||
			(member != nil && member.Enabled && member.Role == storage.RoleAdmin)
		if !isAdmin {
			return "仅已启用的车队管理员可执行静音指令。"
		}
		durStr := strings.ToLower(strings.TrimSpace(args[0]))
		var d time.Duration
		switch durStr {
		case "off":
			if ctx.Err() != nil {
				return ""
			}
			if err := n.store.UpdateTelegramMutedUntilContext(ctx, cp.ID, ""); err != nil {
				return "解除静音失败: " + tgEsc(err.Error())
			}
			return fmt.Sprintf("🔔 <b>已解除告警静音</b>\n车队：<code>%s</code>", tgEsc(cp.Name))
		case "30m":
			d = 30 * time.Minute
		case "2h":
			d = 2 * time.Hour
		case "24h":
			d = 24 * time.Hour
		default:
			return "无效时长，仅支持预设值：30m / 2h / 24h / off。"
		}
		if ctx.Err() != nil {
			return ""
		}
		until := time.Now().UTC().Add(d)
		if err := n.store.UpdateTelegramMutedUntilContext(ctx, cp.ID, until.Format(time.RFC3339)); err != nil {
			return "保存静音配置失败: " + tgEsc(err.Error())
		}
		return fmt.Sprintf("🔇 <b>已静音告警 %s</b>\n车队：<code>%s</code> · 至 <code>%s</code>",
			tgEsc(durStr), tgEsc(cp.Name), tgEsc(until.In(n.loc).Format("01-02 15:04")))

	default:
		return "未知指令，发送 /help 查看可用命令。"
	}
}

func (n *Notifier) handleCommand(ctx context.Context, botToken string, msg *tgMessage) {
	if ctx.Err() != nil {
		return
	}
	chatID := strconv.FormatInt(msg.Chat.ID, 10)
	fromID := strconv.FormatInt(msg.From.ID, 10)
	reply, markup := n.handleCommandWithMarkup(ctx, botToken, chatID, msg.Chat.Type, fromID, msg.Text)
	if reply != "" && ctx.Err() == nil {
		_ = n.SendMessageWithMarkupContext(ctx, botToken, chatID, reply, markup)
	}
}

func selectChats(cfg *storage.TelegramConfig, target string) []string {
	if cfg == nil {
		return nil
	}
	admin := strings.TrimSpace(cfg.AdminChatID)
	group := strings.TrimSpace(cfg.GroupChatID)
	var out []string
	add := func(id string) {
		if id == "" {
			return
		}
		for _, e := range out {
			if e == id {
				return
			}
		}
		out = append(out, id)
	}
	switch target {
	case "none":
		return nil
	case "admin":
		add(admin)
	case "group":
		add(group)
	case "both":
		add(admin)
		add(group)
	}
	return out
}

// RedactError 对外返回错误前统一清除 Bot URL 中的凭据，重复调用也只扫描一次。
func RedactError(err error) error { return redactTokenError(err, "") }
