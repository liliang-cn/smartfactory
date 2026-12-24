package pipelines

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// WebhookConfig stores per-company outbound webhook settings on disk (0600).
// Raw Secret is never returned by Overview or SaveWebhook.
type WebhookConfig struct {
	Enabled        bool       `json:"enabled"`
	URL            string     `json:"url"`
	Format         string     `json:"format"` // generic | wecom | dingtalk | feishu
	Secret         string     `json:"secret,omitempty"`
	OnTrigger      bool       `json:"on_trigger"`
	OnDigest       bool       `json:"on_digest"`
	OnGuardPending bool       `json:"on_guard_pending"`
	LastSentAt     *time.Time `json:"last_sent_at,omitempty"`
	LastError      string     `json:"last_error,omitempty"`
	SentCount      int64      `json:"sent_count,omitempty"`
	FailedCount    int64      `json:"failed_count,omitempty"`
}

// WebhookInput updates a company's webhook configuration.
// An empty Secret preserves any previously stored secret.
type WebhookInput struct {
	Enabled        bool   `json:"enabled"`
	URL            string `json:"url"`
	Format         string `json:"format"`
	Secret         string `json:"secret,omitempty"`
	OnTrigger      bool   `json:"on_trigger"`
	OnDigest       bool   `json:"on_digest"`
	OnGuardPending bool   `json:"on_guard_pending"`
}

// WebhookView is the secret-redacted representation of WebhookConfig returned via APIs.
type WebhookView struct {
	Enabled        bool       `json:"enabled"`
	URL            string     `json:"url"`
	Format         string     `json:"format"`
	HasSecret      bool       `json:"has_secret"`
	OnTrigger      bool       `json:"on_trigger"`
	OnDigest       bool       `json:"on_digest"`
	OnGuardPending bool       `json:"on_guard_pending"`
	LastSentAt     *time.Time `json:"last_sent_at,omitempty"`
	LastError      string     `json:"last_error,omitempty"`
	SentCount      int64      `json:"sent_count"`
	FailedCount    int64      `json:"failed_count"`
}

func defaultWebhookConfig() WebhookConfig {
	return WebhookConfig{
		Enabled:        false,
		Format:         "generic",
		OnTrigger:      true,
		OnDigest:       true,
		OnGuardPending: true,
	}
}

func normalizeWebhookConfig(w *WebhookConfig) {
	if strings.TrimSpace(w.Format) == "" {
		w.Format = "generic"
	}
}

func (w WebhookConfig) view() WebhookView {
	return WebhookView{
		Enabled:        w.Enabled,
		URL:            w.URL,
		Format:         w.Format,
		HasSecret:      w.Secret != "",
		OnTrigger:      w.OnTrigger,
		OnDigest:       w.OnDigest,
		OnGuardPending: w.OnGuardPending,
		LastSentAt:     w.LastSentAt,
		LastError:      w.LastError,
		SentCount:      w.SentCount,
		FailedCount:    w.FailedCount,
	}
}

func validateWebhookURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("%w：Webhook URL 必须是有效的 http 或 https 地址", ErrInvalid)
	}
	return nil
}

// SaveWebhook validates and saves a company's outbound webhook configuration,
// returning a secret-redacted WebhookView.
func (s *Service) SaveWebhook(company string, in WebhookInput) (WebhookView, error) {
	format := strings.ToLower(strings.TrimSpace(in.Format))
	if format == "" {
		format = "generic"
	}
	switch format {
	case "generic", "wecom", "dingtalk", "feishu":
	default:
		return WebhookView{}, fmt.Errorf("%w：format 只能是 generic、wecom、dingtalk 或 feishu", ErrInvalid)
	}

	rawURL := strings.TrimSpace(in.URL)
	if in.Enabled && rawURL == "" {
		return WebhookView{}, fmt.Errorf("%w：启用 Webhook 需要填写 URL", ErrInvalid)
	}
	if rawURL != "" {
		if err := validateWebhookURL(rawURL); err != nil {
			return WebhookView{}, err
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.loadLocked(company)
	secret := st.Webhook.Secret
	if sVal := strings.TrimSpace(in.Secret); sVal != "" {
		secret = sVal
	}
	st.Webhook.Enabled = in.Enabled
	st.Webhook.URL = rawURL
	st.Webhook.Format = format
	st.Webhook.Secret = secret
	st.Webhook.OnTrigger = in.OnTrigger
	st.Webhook.OnDigest = in.OnDigest
	st.Webhook.OnGuardPending = in.OnGuardPending
	if err := s.saveLocked(company, st); err != nil {
		return WebhookView{}, err
	}
	return st.Webhook.view(), nil
}

// TestWebhook sends a synchronous test notification to the company's configured webhook URL.
func (s *Service) TestWebhook(ctx context.Context, company string) error {
	s.mu.Lock()
	cfg := s.loadLocked(company).Webhook
	s.mu.Unlock()

	if strings.TrimSpace(cfg.URL) == "" {
		return fmt.Errorf("%w：请先配置 Webhook URL", ErrInvalid)
	}
	if err := validateWebhookURL(cfg.URL); err != nil {
		return err
	}
	return s.deliverWebhook(
		ctx,
		company,
		cfg,
		"test",
		"SmartFactory Webhook 测试通知",
		fmt.Sprintf("公司 %s 的 Webhook 通知通道测试成功。", company),
		map[string]any{"test": true},
		1,
	)
}

// NotifyWebhook asynchronously delivers an outbound webhook notification with bounded concurrency
// and 3x exponential backoff retry. Never blocks the caller.
func (s *Service) NotifyWebhook(company, kind, title, body string, meta map[string]any) {
	s.mu.Lock()
	cfg := s.loadLocked(company).Webhook
	baseCtx := s.runCtx
	s.mu.Unlock()

	if !cfg.Enabled || strings.TrimSpace(cfg.URL) == "" {
		return
	}
	switch kind {
	case "trigger":
		if !cfg.OnTrigger {
			return
		}
	case "digest":
		if !cfg.OnDigest {
			return
		}
	case "guard_pending":
		if !cfg.OnGuardPending {
			return
		}
	}
	if baseCtx == nil {
		baseCtx = context.Background()
	}

	// Copy meta so caller mutations cannot race with async delivery.
	var metaCopy map[string]any
	if len(meta) > 0 {
		metaCopy = make(map[string]any, len(meta))
		for k, v := range meta {
			metaCopy[k] = v
		}
	}

	select {
	case s.webhookSem <- struct{}{}:
	default:
		s.Log.Warn("pipelines: webhook queue full, dropping notification", "company", company, "kind", kind)
		return
	}

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer func() { <-s.webhookSem }()
		if err := s.deliverWebhook(baseCtx, company, cfg, kind, title, body, metaCopy, 3); err != nil {
			s.Log.Warn("pipelines: webhook delivery failed", "company", company, "kind", kind, "err", err)
		}
	}()
}

// NotifyGuardPending emits a non-blocking webhook notification when a writeback action
// enters pending guard approval (when Webhook.Enabled && Webhook.OnGuardPending).
func (s *Service) NotifyGuardPending(company, plant, asset, detail string) {
	target := strings.Trim(plant+"/"+asset, "/")
	title := "待审批写回"
	if target != "" {
		title += "：" + target
	}
	s.NotifyWebhook(company, "guard_pending", title, detail, map[string]any{
		"plant": plant,
		"asset": asset,
	})
}

func (s *Service) deliverWebhook(ctx context.Context, company string, cfg WebhookConfig, kind, title, body string, meta map[string]any, maxAttempts int) error {
	if maxAttempts <= 0 {
		maxAttempts = 1
	}
	payload, err := buildWebhookPayload(cfg.Format, company, kind, title, body, meta, s.Now())
	if err != nil {
		return err
	}
	client := s.webhookHTTP
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	backoff := s.webhookBackoff
	if backoff <= 0 {
		backoff = 500 * time.Millisecond
	}

	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		if attempt > 0 {
			wait := backoff << (attempt - 1)
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				lastErr = ctx.Err()
				goto done
			case <-timer.C:
			}
		}
		reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, cfg.URL, bytes.NewReader(payload))
		if err != nil {
			cancel()
			lastErr = err
			break
		}
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
		req.Header.Set("User-Agent", "smartfactory-webhook/1.0")
		req.Header.Set("X-SF-Event", kind)
		if cfg.Secret != "" {
			req.Header.Set("X-SF-Signature", signWebhookPayload(cfg.Secret, payload))
		}
		resp, err := client.Do(req)
		if err != nil {
			cancel()
			lastErr = err
			continue
		}
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		resp.Body.Close()
		cancel()
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			now := s.Now()
			s.mu.Lock()
			st := s.loadLocked(company)
			st.Webhook.LastSentAt = &now
			st.Webhook.LastError = ""
			st.Webhook.SentCount++
			_ = s.saveLocked(company, st)
			s.mu.Unlock()
			return nil
		}
		msg := strings.TrimSpace(string(respBody))
		if msg != "" {
			lastErr = fmt.Errorf("webhook HTTP %d: %s", resp.StatusCode, msg)
		} else {
			lastErr = fmt.Errorf("webhook HTTP %d", resp.StatusCode)
		}
	}

done:
	if lastErr == nil {
		lastErr = fmt.Errorf("webhook delivery failed")
	}
	s.mu.Lock()
	st := s.loadLocked(company)
	st.Webhook.LastError = lastErr.Error()
	st.Webhook.FailedCount++
	_ = s.saveLocked(company, st)
	s.mu.Unlock()
	return lastErr
}

func signWebhookPayload(secret string, payload []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(payload)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func buildWebhookPayload(format, company, kind, title, body string, meta map[string]any, now time.Time) ([]byte, error) {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "wecom":
		content := "### " + title
		if strings.TrimSpace(body) != "" {
			content += "\n" + body
		}
		return json.Marshal(map[string]any{
			"msgtype": "markdown",
			"markdown": map[string]string{
				"content": content,
			},
		})
	case "dingtalk":
		text := "### " + title
		if strings.TrimSpace(body) != "" {
			text += "\n\n" + body
		}
		return json.Marshal(map[string]any{
			"msgtype": "markdown",
			"markdown": map[string]string{
				"title": title,
				"text":  text,
			},
		})
	case "feishu":
		return json.Marshal(map[string]any{
			"msg_type": "post",
			"content": map[string]any{
				"post": map[string]any{
					"zh_cn": map[string]any{
						"title": title,
						"content": [][]map[string]string{
							{
								{"tag": "text", "text": body},
							},
						},
					},
				},
			},
		})
	default:
		msg := map[string]any{
			"event":   kind,
			"company": company,
			"title":   title,
			"body":    body,
			"sent_at": now.UTC().Format(time.RFC3339),
		}
		if len(meta) > 0 {
			msg["meta"] = meta
		}
		return json.Marshal(msg)
	}
}
