package notify

import (
	"fmt"
	"html"
	"math"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/agy-quota/agy-quota/internal/guard"
	"github.com/agy-quota/agy-quota/internal/pricing"
)

var reHTMLTag = regexp.MustCompile(`<[^>]*>`)

func tgEsc(s string) string {
	return html.EscapeString(s)
}

func tgProgressBar(pct float64, width int) string {
	if width <= 0 {
		width = 10
	}
	if math.IsNaN(pct) || math.IsInf(pct, 0) {
		pct = 0
	}
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	filled := int(math.Round((pct / 100.0) * float64(width)))
	if filled < 0 {
		filled = 0
	}
	if filled > width {
		filled = width
	}
	return strings.Repeat("▰", filled) + strings.Repeat("▱", width-filled)
}

func tgSeverityMeta(sev string) (emoji, label string) {
	switch strings.ToLower(strings.TrimSpace(sev)) {
	case "critical":
		return "🔴", "紧急触限"
	case "warn":
		return "🟡", "预警提醒"
	default:
		return "🔵", "系统通知"
	}
}

func tgFormatCountdownCN(resetISO string, nowUTC time.Time, loc *time.Location) (countdown string, abs string) {
	raw := strings.TrimSpace(resetISO)
	if raw == "" {
		return "", ""
	}
	t, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		t, err = time.Parse(time.RFC3339, raw)
		if err != nil {
			return raw, ""
		}
	}
	if loc == nil {
		loc = time.UTC
	}
	abs = t.In(loc).Format("01/02 15:04")
	diff := t.UTC().Sub(nowUTC.UTC())
	if diff <= 0 {
		return "即将重置", abs
	}
	if diff < time.Minute {
		return "不足1分钟后", abs
	}
	totalMins := int(diff.Minutes())
	days := totalMins / 1440
	hours := (totalMins % 1440) / 60
	mins := totalMins % 60
	switch {
	case days >= 1 && hours > 0:
		countdown = fmt.Sprintf("%d天 %d小时后", days, hours)
	case days >= 1:
		countdown = fmt.Sprintf("%d天后", days)
	case hours >= 1 && mins > 0:
		countdown = fmt.Sprintf("%d小时 %d分钟后", hours, mins)
	case hours >= 1:
		countdown = fmt.Sprintf("%d小时后", hours)
	default:
		countdown = fmt.Sprintf("%d分钟后", mins)
	}
	return countdown, abs
}

func tgOnlineBadge(lastHB string, nowUTC time.Time) string {
	s := strings.TrimSpace(lastHB)
	if s == "" {
		return "⚫ 未上报"
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		t, err = time.Parse(time.RFC3339, s)
		if err != nil {
			return "⚫ 未上报"
		}
	}
	age := nowUTC.UTC().Sub(t.UTC())
	if age < 0 || age <= 10*time.Minute {
		return "🟢 在线"
	}
	if age <= 2*time.Hour {
		return "🟡 近期活跃"
	}
	return "⚪ 离线"
}

func tgRankMedal(idx int) string {
	switch idx {
	case 0:
		return "🥇"
	case 1:
		return "🥈"
	case 2:
		return "🥉"
	default:
		return fmt.Sprintf("%d.", idx+1)
	}
}

func tgStripHTML(s string) string {
	cleaned := reHTMLTag.ReplaceAllString(s, "")
	return html.UnescapeString(cleaned)
}

func tgSanitizeAlertLog(s string) string {
	return strings.TrimSpace(reHTMLTag.ReplaceAllString(tgStripHTML(s), ""))
}

func tgAlertCategoryIcon(ruleKey, severity string) string {
	rk := strings.ToLower(strings.TrimSpace(ruleKey))
	sev := strings.ToLower(strings.TrimSpace(severity))
	switch {
	case strings.HasPrefix(rk, "unknown_model:"):
		return "🧩"
	case strings.HasPrefix(rk, "pool_low_watermark:"):
		if sev == "critical" {
			return "🚨"
		}
		return "⚠️"
	case strings.HasPrefix(rk, "pool_official_reset:"):
		return "🔄"
	case strings.HasPrefix(rk, "unreported_gap:"):
		return "📡"
	case strings.HasPrefix(rk, "member_offline_during_drain:"):
		return "💤"
	case strings.HasPrefix(rk, "member_window_quota:"):
		if sev == "critical" {
			return "🔴"
		}
		return "🟡"
	case strings.HasPrefix(rk, "custom_limit_rule:"):
		return "🛡️"
	case strings.HasPrefix(rk, "member_joined:"), strings.HasPrefix(rk, "member_device_bound:"):
		return "🎉"
	default:
		icon, _ := tgSeverityMeta(severity)
		return icon
	}
}

func tgParseCarpoolTitlePrefix(title string) (carpoolName, cleanTitle string) {
	t := strings.TrimSpace(title)
	if strings.HasPrefix(t, "[") {
		if idx := strings.IndexByte(t, ']'); idx > 1 {
			carpoolName = strings.TrimSpace(t[1:idx])
			cleanTitle = strings.TrimSpace(t[idx+1:])
			if cleanTitle == "" {
				cleanTitle = t
			}
			return carpoolName, cleanTitle
		}
	}
	return "", t
}

func formatAlertHTML(alert guard.PendingAlert, nowLocal time.Time) string {
	icon := tgAlertCategoryIcon(alert.RuleKey, alert.Severity)
	_, sevLabel := tgSeverityMeta(alert.Severity)
	carpoolName, cleanTitle := tgParseCarpoolTitlePrefix(alert.Title)

	var b strings.Builder
	b.WriteString(fmt.Sprintf("%s <b>%s</b>\n", icon, tgEsc(cleanTitle)))

	ts := nowLocal.Format("15:04")
	if carpoolName != "" {
		b.WriteString(fmt.Sprintf("车队：<code>%s</code> · %s · %s\n", tgEsc(carpoolName), tgEsc(sevLabel), ts))
	} else {
		b.WriteString(fmt.Sprintf("级别：%s · %s\n", tgEsc(sevLabel), ts))
	}

	isUnknownModel := strings.HasPrefix(strings.ToLower(strings.TrimSpace(alert.RuleKey)), "unknown_model:")
	msg := strings.TrimSpace(alert.Message)
	if isUnknownModel && msg != "" {
		b.WriteString("<blockquote>")
		rest := ""
		hasSep := false
		if idx := strings.Index(msg, "："); idx >= 0 {
			rest = strings.TrimSpace(msg[idx+len("："):])
			hasSep = true
		} else if idx := strings.IndexByte(msg, ':'); idx >= 0 {
			rest = strings.TrimSpace(msg[idx+1:])
			hasSep = true
		}
		if hasSep {
			items := make([]string, 0)
			for _, m := range strings.Split(rest, ",") {
				item := strings.TrimSpace(m)
				if item != "" {
					items = append(items, fmt.Sprintf("• <code>%s</code>", tgEsc(item)))
				}
			}
			b.WriteString("以下模型暂未配置单价：\n" + strings.Join(items, "\n"))
		} else {
			b.WriteString(tgEsc(msg))
		}
		b.WriteString("</blockquote>\n")
		b.WriteString("💡 <i>请前往 Web 主控台「模型与定价」补录价格后即可自动计入账单。</i>")
		return b.String()
	}

	if msg != "" {
		lines := strings.Split(msg, "\n")
		escaped := make([]string, 0, len(lines))
		for _, ln := range lines {
			escaped = append(escaped, tgEsc(strings.TrimSpace(ln)))
		}
		b.WriteString("<blockquote>" + strings.Join(escaped, "\n") + "</blockquote>")
	}
	return strings.TrimRight(b.String(), "\n")
}

func formatPersonalAlertHTML(alert guard.PendingAlert, nowLocal time.Time) string {
	icon := tgAlertCategoryIcon(alert.RuleKey, alert.Severity)
	_, sevLabel := tgSeverityMeta(alert.Severity)
	carpoolName, cleanTitle := tgParseCarpoolTitlePrefix(alert.Title)

	var b strings.Builder
	b.WriteString(fmt.Sprintf("%s <b>个人推送 · %s</b>\n", icon, tgEsc(cleanTitle)))

	ts := nowLocal.Format("15:04")
	if carpoolName != "" {
		b.WriteString(fmt.Sprintf("车队：<code>%s</code> · %s · %s\n", tgEsc(carpoolName), tgEsc(sevLabel), ts))
	} else {
		b.WriteString(fmt.Sprintf("级别：%s · %s\n", tgEsc(sevLabel), ts))
	}
	if msg := strings.TrimSpace(alert.Message); msg != "" {
		lines := strings.Split(msg, "\n")
		escaped := make([]string, 0, len(lines))
		for _, ln := range lines {
			escaped = append(escaped, tgEsc(strings.TrimSpace(ln)))
		}
		b.WriteString("<blockquote>" + strings.Join(escaped, "\n") + "</blockquote>\n")
	}
	b.WriteString("<i>💡 发送 /me 查看详情 · /notify 管理个人推送</i>")
	return b.String()
}

// ── A+C 混合版式统一格式化助手 ────────────────────────────────────────────────

const tgDivider = "┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄"

func tgPoolIcon(pool string) string {
	if pool == pricing.PoolClaudeGPT {
		return "🟠"
	}
	return "🔵"
}

// tgRuleStatusMeta 将规则状态归一化为 emoji 与中文标签（彻底消除 🔵 与 [ok]）。
func tgRuleStatusMeta(status string) (emoji, label string) {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "critical":
		return "🔴", "触限"
	case "warn":
		return "🟡", "预警"
	default:
		return "🟢", "正常"
	}
}

func tgQuotaStatusDot(status string, usedPct float64) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "critical":
		return "🔴"
	case "warn":
		return "🟡"
	}
	if math.IsNaN(usedPct) || math.IsInf(usedPct, 0) {
		usedPct = 0
	}
	if usedPct <= 0.0001 {
		return "⚪"
	}
	return "🟢"
}

func tgPoolRemainDot(remPct float64) string {
	if math.IsNaN(remPct) || math.IsInf(remPct, 0) {
		remPct = 0
	}
	switch {
	case remPct <= 20:
		return "🔴"
	case remPct <= 40:
		return "🟡"
	default:
		return "🟢"
	}
}

func tgPoolRemainHint(remPct float64) string {
	if math.IsNaN(remPct) || math.IsInf(remPct, 0) {
		remPct = 0
	}
	switch {
	case remPct <= 20:
		return "水位紧张"
	case remPct <= 40:
		return "水位偏低"
	default:
		return "余量充足"
	}
}

func tgIsPureStatWindow(wk string) bool {
	switch strings.ToLower(strings.TrimSpace(wk)) {
	case "today", "30d":
		return true
	default:
		return false
	}
}

func tgPoolWorstStatusMeta(quotas []guard.MemberQuotaSummary) (emoji, label string) {
	hasWarn := false
	for _, q := range quotas {
		if tgIsPureStatWindow(q.WindowKey) {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(q.Status)) {
		case "critical":
			return "🔴", "触限"
		case "warn":
			hasWarn = true
		}
	}
	if hasWarn {
		return "🟡", "预警"
	}
	return "🟢", "正常"
}

func tgWindowOrder(wk string) int {
	switch wk {
	case "today":
		return 0
	case "5h":
		return 1
	case "7d":
		return 2
	case "30d":
		return 3
	default:
		return 99
	}
}

// tgSortQuotas 返回按窗口顺序排序的新切片，绝不修改入参。
func tgSortQuotas(quotas []guard.MemberQuotaSummary) []guard.MemberQuotaSummary {
	out := make([]guard.MemberQuotaSummary, len(quotas))
	copy(out, quotas)
	sort.SliceStable(out, func(i, j int) bool {
		oi, oj := tgWindowOrder(out[i].WindowKey), tgWindowOrder(out[j].WindowKey)
		if oi != oj {
			return oi < oj
		}
		return out[i].WindowKey < out[j].WindowKey
	})
	return out
}

func tgWindowTag(wk string) string {
	switch wk {
	case "today":
		return "<code>今日</code>"
	case "5h":
		return "<code>5h\u00a0\u00a0</code>"
	case "7d":
		return "<code>7d\u00a0\u00a0</code>"
	case "30d":
		return "<code>30d\u00a0</code>"
	default:
		return "<code>" + tgEsc(wk) + "</code>"
	}
}

func tgGroupInt(digits string) string {
	n := len(digits)
	if n <= 3 {
		return digits
	}
	var b strings.Builder
	pre := n % 3
	if pre > 0 {
		b.WriteString(digits[:pre])
		b.WriteString(",")
	}
	for i := pre; i < n; i += 3 {
		b.WriteString(digits[i : i+3])
		if i+3 < n {
			b.WriteString(",")
		}
	}
	return b.String()
}

func tgFormatUSD(v float64) string {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		v = 0
	}
	// 极大值避免 float→int64 溢出。
	if v >= 9.2e16 {
		return "$" + tgGroupInt(fmt.Sprintf("%.0f", v))
	}
	cents := int64(math.Round(v * 100))
	if cents < 100000 {
		return fmt.Sprintf("$%.2f", float64(cents)/100)
	}
	intPart := cents / 100
	frac := cents % 100
	if frac == 0 {
		return "$" + tgGroupInt(fmt.Sprintf("%d", intPart))
	}
	return fmt.Sprintf("$%s.%02d", tgGroupInt(fmt.Sprintf("%d", intPart)), frac)
}

func tgFormatTopModelsInline(models []guard.ModelBreakdown, max int) string {
	if max <= 0 {
		return ""
	}
	items := make([]string, 0, max)
	for _, m := range models {
		if len(items) >= max {
			break
		}
		name := strings.TrimSpace(m.Model)
		if name == "" || !(m.SpentUSD > 0) {
			continue
		}
		share := m.SharePct
		if math.IsNaN(share) || math.IsInf(share, 0) {
			share = 0
		}
		items = append(items, fmt.Sprintf("<code>%s</code> (%.0f%%)", tgEsc(name), share))
	}
	return strings.Join(items, " · ")
}

func tgClampPct(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	if v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return v
}

func tgRenderSpendCard(title string, total, gemini, claude float64, topModels []guard.ModelBreakdown) string {
	var b strings.Builder
	b.WriteString(fmt.Sprintf("💸 <b>%s · %s</b>\n<blockquote>", tgEsc(title), tgFormatUSD(total)))

	safeTotal := total
	if math.IsNaN(safeTotal) || math.IsInf(safeTotal, 0) {
		safeTotal = 0
	}
	if safeTotal > 0 {
		gPct := tgClampPct((gemini / safeTotal) * 100)
		cPct := tgClampPct((claude / safeTotal) * 100)
		b.WriteString(fmt.Sprintf("Gemini %s (%.0f%%) · Claude %s (%.0f%%)",
			tgFormatUSD(gemini), gPct, tgFormatUSD(claude), cPct))
	} else {
		b.WriteString("Gemini $0.00 · Claude $0.00 · 暂无消费")
	}
	if top := tgFormatTopModelsInline(topModels, 2); top != "" {
		b.WriteString("\n✨ 主力：" + top)
	}
	b.WriteString("</blockquote>")
	return b.String()
}

func tgFormatMemberQuotaLine(q guard.MemberQuotaSummary, idle bool) string {
	wk := strings.ToLower(strings.TrimSpace(q.WindowKey))
	if wk == "today" {
		if idle || math.IsNaN(q.SpentUSD) || math.IsInf(q.SpentUSD, 0) || q.SpentUSD <= 0.0001 {
			return fmt.Sprintf("⚪ %s $0.00", tgWindowTag(q.WindowKey))
		}
		if !math.IsNaN(q.CapUSD) && !math.IsInf(q.CapUSD, 0) && q.CapUSD > 0 {
			pct := q.UsedPct
			if math.IsNaN(pct) || math.IsInf(pct, 0) || pct < 0 {
				pct = 0
			}
			return fmt.Sprintf("🔹 %s <b>%s</b> · 占 7d <b>%.1f%%</b>",
				tgWindowTag(q.WindowKey), tgFormatUSD(q.SpentUSD), pct)
		}
		return fmt.Sprintf("🔹 %s <b>%s</b>", tgWindowTag(q.WindowKey), tgFormatUSD(q.SpentUSD))
	}
	if wk == "30d" {
		if idle || math.IsNaN(q.SpentUSD) || math.IsInf(q.SpentUSD, 0) || q.SpentUSD <= 0.0001 {
			return fmt.Sprintf("⚪ %s $0.00", tgWindowTag(q.WindowKey))
		}
		return fmt.Sprintf("🔹 %s <b>%s</b>", tgWindowTag(q.WindowKey), tgFormatUSD(q.SpentUSD))
	}
	dot := "⚪"
	if !idle {
		dot = tgQuotaStatusDot(q.Status, q.UsedPct)
	}
	return fmt.Sprintf("%s %s %s <b>%.1f%%</b> · %s/%s",
		dot, tgWindowTag(q.WindowKey), tgProgressBar(q.UsedPct, 8),
		q.UsedPct, tgFormatUSD(q.SpentUSD), tgFormatUSD(q.CapUSD))
}

// tgRenderMemberQuotaAndRules 渲染成员额度看板与规则，返回（正常看板、风控预警、可折叠明细）。
func tgRenderMemberQuotaAndRules(eval *guard.MemberEvaluation) (activeBlock, alertRulesBlock, expandableBlock string) {
	if eval == nil {
		return "", "", ""
	}

	type quotaGroup struct {
		key    string
		quotas []guard.MemberQuotaSummary
	}
	var activeGroups, idleGroups []quotaGroup
	for _, key := range []string{pricing.PoolGemini, pricing.PoolClaudeGPT} {
		var qs []guard.MemberQuotaSummary
		for _, q := range eval.Quotas {
			if q.Pool == key {
				qs = append(qs, q)
			}
		}
		if len(qs) == 0 {
			continue
		}
		qs = tgSortQuotas(qs)
		active := false
		for _, q := range qs {
			st := strings.ToLower(strings.TrimSpace(q.Status))
			isPureStat := tgIsPureStatWindow(q.WindowKey)
			if q.SpentUSD > 0.0001 || (!isPureStat && (st == "warn" || st == "critical")) {
				active = true
				break
			}
		}
		g := quotaGroup{key: key, quotas: qs}
		if active {
			activeGroups = append(activeGroups, g)
		} else {
			idleGroups = append(idleGroups, g)
		}
	}

	if len(activeGroups) > 0 {
		var b strings.Builder
		b.WriteString("📊 <b>我的额度</b>\n<blockquote>")
		for gi, g := range activeGroups {
			if gi > 0 {
				b.WriteString("\n\n")
			}
			emoji, label := tgPoolWorstStatusMeta(g.quotas)
			b.WriteString(fmt.Sprintf("%s <b>%s</b> · %s %s\n", tgPoolIcon(g.key), tgEsc(pricing.PoolDisplayName(g.key)), emoji, label))
			b.WriteString(tgDivider + "\n")
			for qi, q := range g.quotas {
				if qi > 0 {
					b.WriteString("\n")
				}
				b.WriteString(tgFormatMemberQuotaLine(q, false))
			}
		}
		b.WriteString("</blockquote>")
		activeBlock = b.String()
	}

	var alertStatuses, okStatuses []guard.RuleStatus
	for _, rs := range eval.RuleStatuses {
		switch strings.ToLower(strings.TrimSpace(rs.Status)) {
		case "warn", "critical":
			alertStatuses = append(alertStatuses, rs)
		default:
			okStatuses = append(okStatuses, rs)
		}
	}

	if len(alertStatuses) > 0 {
		var b strings.Builder
		b.WriteString("🛡️ <b>风控预警</b>\n<blockquote>")
		for i, rs := range alertStatuses {
			if i > 0 {
				b.WriteString("\n")
			}
			rIcon, rLabel := tgRuleStatusMeta(rs.Status)
			b.WriteString(fmt.Sprintf("%s %s · <b>%.1f%%</b>（%s）", rIcon, tgEsc(rs.Name), rs.UsedPct, rLabel))
		}
		b.WriteString("</blockquote>")
		alertRulesBlock = b.String()
	}

	if len(idleGroups) > 0 || len(okStatuses) > 0 {
		var b strings.Builder
		b.WriteString("📎 <b>次要明细与风控</b> <i>（点击展开）</i>\n<blockquote expandable>")
		for _, g := range idleGroups {
			b.WriteString(fmt.Sprintf("\n%s %s：全窗口空闲 (0.0%%)", tgPoolIcon(g.key), tgEsc(pricing.PoolDisplayName(g.key))))
		}
		if len(okStatuses) > 0 {
			if len(alertStatuses) == 0 {
				b.WriteString(fmt.Sprintf("\n🛡️ 风控规则：✅ %d/%d 全部正常", len(okStatuses), len(eval.RuleStatuses)))
			} else {
				b.WriteString(fmt.Sprintf("\n🛡️ 其余正常规则：%d 项", len(okStatuses)))
			}
		}
		b.WriteString("\n" + tgDivider)
		for _, g := range idleGroups {
			b.WriteString(fmt.Sprintf("\n%s <b>%s限额</b>", tgPoolIcon(g.key), tgEsc(pricing.PoolDisplayName(g.key))))
			for _, q := range g.quotas {
				b.WriteString("\n" + tgFormatMemberQuotaLine(q, true))
			}
		}
		if len(okStatuses) > 0 {
			b.WriteString("\n🛡️ <b>风控规则明细</b>")
			for _, rs := range okStatuses {
				rIcon, rLabel := tgRuleStatusMeta(rs.Status)
				b.WriteString(fmt.Sprintf("\n%s %s · %.1f%%（%s）", rIcon, tgEsc(rs.Name), rs.UsedPct, rLabel))
			}
		}
		b.WriteString("</blockquote>")
		expandableBlock = b.String()
	}

	return activeBlock, alertRulesBlock, expandableBlock
}

func tgFindPoolSummary(pools []guard.PoolSummary, poolKey, wk string) (guard.PoolSummary, bool) {
	for _, p := range pools {
		if p.Pool == poolKey && p.WindowKey == wk {
			return p, true
		}
	}
	return guard.PoolSummary{}, false
}

// tgRenderSharedPoolsCard 渲染双池共享水位卡片（含 <blockquote> 包裹）。
// 缺失的窗口不会被伪造成 0/$0.00，而是显式标注“暂无数据”。
func tgRenderSharedPoolsCard(pools []guard.PoolSummary, allSummaries map[string]map[string]guard.PoolSummary, showTodaySpend bool, nowUTC time.Time, loc *time.Location) string {
	type poolView struct {
		key      string
		hasWeek  bool
		week     guard.PoolSummary
		hasToday bool
		todayUSD float64
	}
	var views []poolView
	for _, poolKey := range []string{pricing.PoolGemini, pricing.PoolClaudeGPT} {
		view := poolView{key: poolKey}
		byWin, poolOK := allSummaries[poolKey]
		if poolOK {
			view.week, view.hasWeek = byWin["7d"]
		}
		if !view.hasWeek {
			view.week, view.hasWeek = tgFindPoolSummary(pools, poolKey, "7d")
		}
		// 个人日报（showTodaySpend == false）绝不读取团队聚合的今日消费，
		// 避免隐私侧信道与无用查询。
		if showTodaySpend {
			if poolOK {
				if tp, ok := byWin["today"]; ok {
					view.hasToday = true
					view.todayUSD = tp.SpentUSD
				}
			}
			if !view.hasToday {
				if tp, ok := tgFindPoolSummary(pools, poolKey, "today"); ok {
					view.hasToday = true
					view.todayUSD = tp.SpentUSD
				}
			}
		}
		if view.hasWeek || (showTodaySpend && view.hasToday) {
			views = append(views, view)
		}
	}

	if len(views) == 0 {
		return "<blockquote>• 暂无池水位数据</blockquote>"
	}

	var b strings.Builder
	b.WriteString("<blockquote>")
	for i, v := range views {
		if i > 0 {
			b.WriteString("\n" + tgDivider + "\n")
		}
		if showTodaySpend {
			if v.hasToday {
				b.WriteString(fmt.Sprintf("%s <b>%s</b> · 今日 <b>%s</b>\n",
					tgPoolIcon(v.key), tgEsc(pricing.PoolDisplayName(v.key)), tgFormatUSD(v.todayUSD)))
			} else {
				b.WriteString(fmt.Sprintf("%s <b>%s</b> · 今日 暂无数据\n",
					tgPoolIcon(v.key), tgEsc(pricing.PoolDisplayName(v.key))))
			}
			if !v.hasWeek {
				b.WriteString("⚪ 暂无周期水位数据")
				continue
			}
			remPct := v.week.RemainingPct
			pctLabel := "参考剩"
			if v.week.HasOfficialSnapshot {
				remPct = v.week.OfficialRemainingPct
				pctLabel = "官方剩"
			}
			b.WriteString(fmt.Sprintf("%s %s %s <b>%.1f%%</b>",
				tgPoolRemainDot(remPct), tgProgressBar(remPct, 8), pctLabel, remPct))
			if v.week.ResetTime != "" {
				cd, abs := tgFormatCountdownCN(v.week.ResetTime, nowUTC, loc)
				if abs != "" {
					b.WriteString(fmt.Sprintf(" · %s (%s)", tgEsc(cd), tgEsc(abs)))
				} else if cd != "" {
					b.WriteString(fmt.Sprintf(" · %s", tgEsc(cd)))
				}
			} else {
				b.WriteString(" · " + tgPoolRemainHint(remPct))
			}
		} else {
			if !v.hasWeek {
				continue
			}
			remPct := v.week.RemainingPct
			pctLabel := "参考剩"
			if v.week.HasOfficialSnapshot {
				remPct = v.week.OfficialRemainingPct
				pctLabel = "官方剩"
			}
			b.WriteString(fmt.Sprintf("%s <b>%s</b> · %s <b>%.1f%%</b>\n",
				tgPoolIcon(v.key), tgEsc(pricing.PoolDisplayName(v.key)), pctLabel, remPct))
			b.WriteString(fmt.Sprintf("%s %s", tgPoolRemainDot(remPct), tgProgressBar(remPct, 8)))
			if v.week.ResetTime != "" {
				cd, abs := tgFormatCountdownCN(v.week.ResetTime, nowUTC, loc)
				if abs != "" {
					b.WriteString(fmt.Sprintf(" · %s重置 (%s)", tgEsc(cd), tgEsc(abs)))
				} else if cd != "" {
					b.WriteString(fmt.Sprintf(" · %s重置", tgEsc(cd)))
				}
			} else {
				b.WriteString(" · " + tgPoolRemainHint(remPct))
			}
		}
	}
	b.WriteString("</blockquote>")
	return b.String()
}

// tgRenderStatusPoolsCard 渲染 /status 的双池实时水位卡片（含 <blockquote> 包裹）。
// 缺失的池或窗口显式标注“暂无数据”，不会伪造 0% / $0.00 行。
func tgRenderStatusPoolsCard(allSummaries map[string]map[string]guard.PoolSummary, nowUTC time.Time, loc *time.Location) string {
	var b strings.Builder
	b.WriteString("<blockquote>")
	for idx, pool := range []string{pricing.PoolGemini, pricing.PoolClaudeGPT} {
		if idx > 0 {
			b.WriteString("\n" + tgDivider)
		}
		b.WriteString(fmt.Sprintf("\n%s <b>%s</b>", tgPoolIcon(pool), tgEsc(pricing.PoolDisplayName(pool))))
		byWin, poolOK := allSummaries[pool]
		for _, wk := range []string{"5h", "7d", "30d"} {
			p, ok := byWin[wk]
			if !poolOK || !ok {
				b.WriteString(fmt.Sprintf("\n⚪ %s 暂无数据", tgWindowTag(wk)))
				continue
			}
			if wk == "30d" {
				if math.IsNaN(p.SpentUSD) || math.IsInf(p.SpentUSD, 0) || p.SpentUSD <= 0.0001 {
					b.WriteString(fmt.Sprintf("\n⚪ %s 累计 $0.00", tgWindowTag(wk)))
				} else {
					b.WriteString(fmt.Sprintf("\n🔹 %s 累计 <b>%s</b>", tgWindowTag(wk), tgFormatUSD(p.SpentUSD)))
				}
				continue
			}
			remPct := p.RemainingPct
			if p.HasOfficialSnapshot {
				remPct = p.OfficialRemainingPct
			}
			line := fmt.Sprintf("\n%s %s %s <b>%.1f%%</b> · %s/%s",
				tgPoolRemainDot(remPct), tgWindowTag(wk), tgProgressBar(remPct, 8),
				remPct, tgFormatUSD(p.SpentUSD), tgFormatUSD(p.EffectiveCapUSD))
			if p.HasOfficialSnapshot {
				line += " (官方)"
			}
			if p.ResetTime != "" {
				cd, abs := tgFormatCountdownCN(p.ResetTime, nowUTC, loc)
				if abs != "" {
					line += fmt.Sprintf("\n   ⏱ %s重置 (%s)", tgEsc(cd), tgEsc(abs))
				} else if cd != "" {
					line += fmt.Sprintf("\n   ⏱ %s重置", tgEsc(cd))
				}
			}
			b.WriteString(line)
		}
	}
	b.WriteString("\n</blockquote>")
	return b.String()
}
