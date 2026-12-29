package server

import (
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/agy-quota/agy-quota/internal/pricing"
	"github.com/agy-quota/agy-quota/internal/storage"
)

type manualOfficialQuotaRequest struct {
	RemainingFraction *float64                     `json:"remaining_fraction"`
	ResetCycle        bool                         `json:"reset_cycle"`
	Buckets           []manualOfficialQuotaRequest `json:"buckets"`
	ObservedAt        string                       `json:"observed_at"`
	BucketID          string                       `json:"bucket_id,omitempty"`
	Pool              string                       `json:"pool,omitempty"`
	WindowType        string                       `json:"window_type,omitempty"`
	RemainingPct      *float64                     `json:"remaining_pct"`
	ResetTime         string                       `json:"reset_time,omitempty"`
	CarpoolID         int64                        `json:"carpool_id,omitempty"`
}

// handleManualOfficialQuota 允许车队成员/访客/站长在网页手动填入 AGY 界面看到的官方剩余百分比（0 次 CLI 调用、受 CSRF 保护与车队隔离）。
func (s *Server) handleManualOfficialQuota(w http.ResponseWriter, r *http.Request, auth *AuthContext) {
	var req manualOfficialQuotaRequest
	if code, msg := decodeJSONWithLimit(w, r, 8<<10, &req); code != 0 {
		writeError(w, code, msg)
		return
	}

	targetCarpoolID := auth.CarpoolID
	if auth.IsOwner && req.CarpoolID > 0 {
		cp, err := s.store.GetCarpoolByID(req.CarpoolID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "查询车队失败")
			return
		}
		if cp == nil {
			writeError(w, http.StatusNotFound, "目标车队不存在")
			return
		}
		targetCarpoolID = cp.ID
	}
	if targetCarpoolID <= 0 {
		writeError(w, http.StatusBadRequest, "未指定有效车队")
		return
	}

	if req.ResetCycle && !auth.IsOwner {
		writeError(w, 403, "仅站长可重置本周期个人统计")
		return
	}
	var reporterID int64
	if auth.Member != nil {
		reporterID = auth.Member.ID
	}

	items := req.Buckets
	if len(items) == 0 {
		items = []manualOfficialQuotaRequest{req}
	}
	snaps := make([]storage.OfficialQuotaSnapshot, 0, len(items))
	nowUTC := s.nowFunc().UTC()
	for _, req := range items {
		if req.RemainingFraction != nil {
			pct := *req.RemainingFraction * 100
			req.RemainingPct = &pct
		}
		bucketID := resolveManualBucketID(req.BucketID, req.Pool, req.WindowType)
		if !storage.IsValidOfficialQuotaBucket(bucketID) {
			writeError(w, http.StatusBadRequest, "请选择有效的配额池（Gemini / Claude & GPT）与时间窗口（7 天 / 5 小时）")
			return
		}

		if req.RemainingPct == nil || math.IsNaN(*req.RemainingPct) || math.IsInf(*req.RemainingPct, 0) {
			writeError(w, http.StatusBadRequest, "请输入 0 到 100 之间的官方剩余百分比")
			return
		}
		pct := *req.RemainingPct
		if pct < 0 || pct > 100 {
			writeError(w, http.StatusBadRequest, "官方剩余百分比必须在 0 到 100 之间")
			return
		}

		resetStr := ""
		if rawReset := strings.TrimSpace(req.ResetTime); rawReset != "" {
			resetUTC, err := parseManualResetTime(rawReset)
			if err != nil {
				writeError(w, http.StatusBadRequest, "重置时间格式无效，请使用有效日期时间（RFC3339 或 YYYY-MM-DDTHH:MM）")
				return
			}
			if !resetUTC.After(nowUTC) {
				writeError(w, http.StatusBadRequest, "重置时间需晚于当前时间")
				return
			}
			if resetUTC.After(nowUTC.Add(15 * 24 * time.Hour)) {
				writeError(w, http.StatusBadRequest, "重置时间超出合理范围（最多 15 天内）")
				return
			}
			resetStr = resetUTC.Format(time.RFC3339)
		}

		snap := storage.OfficialQuotaSnapshot{
			BucketID:          bucketID,
			RemainingFraction: pct / 100.0,
			ResetTime:         resetStr,
			ObservedAt:        nowUTC.Format(time.RFC3339Nano),
			Source:            "manual",
		}

		if req.ObservedAt != "" {
			snap.ObservedAt = req.ObservedAt
		}
		snaps = append(snaps, snap)
	}
	if req.ResetCycle {
		s.engine.SnapshotCalibratedCapsBeforeReset(targetCarpoolID)
	}
	updated := 0
	for _, snap := range snaps {
		_, err := s.store.UpsertOfficialQuotaSnapshotDetailed(targetCarpoolID, reporterID, snap, nowUTC, storage.QuotaSnapshotUpsertOptions{ForceResetAnchor: req.ResetCycle, AllowLegacyResetTime: true})
		if err != nil {
			writeError(w, 400, err.Error())
			return
		}
		updated++
	}
	s.triggerAsyncCheck(targetCarpoolID)
	snap := snaps[0]
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"updated":  updated,
		"snapshot": snap,
	})
}

func resolveManualBucketID(rawBucket, pool, win string) string {
	b := strings.TrimSpace(rawBucket)
	if storage.IsValidOfficialQuotaBucket(b) {
		return b
	}
	p := strings.ToLower(strings.TrimSpace(pool))
	w := strings.ToLower(strings.TrimSpace(win))
	switch p {
	case pricing.PoolGemini:
		switch w {
		case "7d", "weekly":
			return "gemini-weekly"
		case "5h":
			return "gemini-5h"
		}
	case pricing.PoolClaudeGPT, "3p", "third_party", "claude":
		switch w {
		case "7d", "weekly":
			return "3p-weekly"
		case "5h":
			return "3p-5h"
		}
	}
	return ""
}

func parseManualResetTime(raw string) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t.UTC(), nil
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t.UTC(), nil
	}
	// 兼容网页 <input type="datetime-local">（默认按东八区 UTC+8 解析）
	shanghai := time.FixedZone("CST", 8*3600)
	for _, layout := range []string{"2006-01-02T15:04:05", "2006-01-02T15:04", "2006-01-02 15:04:05", "2006-01-02 15:04"} {
		if t, err := time.ParseInLocation(layout, raw, shanghai); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, http.ErrNotSupported
}
