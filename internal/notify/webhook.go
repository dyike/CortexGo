package notify

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/dyike/CortexGo/internal/config"
)

// SendAll dispatches a notification to all configured webhook channels (Feishu & DingTalk).
func SendAll(ctx context.Context, cfg config.Config, title, content string) []error {
	var errs []error
	if strings.TrimSpace(cfg.FeishuWebhook) != "" {
		if err := SendFeishu(ctx, cfg.FeishuWebhook, cfg.FeishuSecret, title, content); err != nil {
			errs = append(errs, fmt.Errorf("飞书推送: %w", err))
		}
	}
	if strings.TrimSpace(cfg.DingTalkWebhook) != "" {
		if err := SendDingTalk(ctx, cfg.DingTalkWebhook, cfg.DingTalkSecret, title, content); err != nil {
			errs = append(errs, fmt.Errorf("钉钉推送: %w", err))
		}
	}
	return errs
}

// SendFeishu pushes a message to a Feishu custom bot webhook (optional HMAC-SHA256 signing).
func SendFeishu(ctx context.Context, webhookURL, secret, title, content string) error {
	payload := map[string]any{
		"msg_type": "text",
		"content": map[string]string{
			"text": fmt.Sprintf("【CortexGo】%s\n%s", title, content),
		},
	}
	if strings.TrimSpace(secret) != "" {
		ts := strconv.FormatInt(time.Now().Unix(), 10)
		stringToSign := ts + "\n" + secret
		mac := hmac.New(sha256.New, []byte(stringToSign))
		payload["timestamp"] = ts
		payload["sign"] = base64.StdEncoding.EncodeToString(mac.Sum(nil))
	}

	body, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, webhookURL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{Timeout: 8 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	var res struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&res)
	if resp.StatusCode >= 300 || res.Code != 0 {
		return fmt.Errorf("status=%d code=%d msg=%s", resp.StatusCode, res.Code, res.Msg)
	}
	return nil
}

// SendDingTalk pushes a Markdown message to a DingTalk custom bot webhook (optional signing).
func SendDingTalk(ctx context.Context, webhookURL, secret, title, content string) error {
	target := webhookURL
	if strings.TrimSpace(secret) != "" {
		ts := strconv.FormatInt(time.Now().UnixMilli(), 10)
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write([]byte(ts + "\n" + secret))
		sign := url.QueryEscape(base64.StdEncoding.EncodeToString(mac.Sum(nil)))
		sep := "?"
		if strings.Contains(target, "?") {
			sep = "&"
		}
		target = fmt.Sprintf("%s%stimestamp=%s&sign=%s", target, sep, ts, sign)
	}

	payload := map[string]any{
		"msgtype": "markdown",
		"markdown": map[string]string{
			"title": title,
			"text":  fmt.Sprintf("### %s\n\n%s", title, content),
		},
	}
	body, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{Timeout: 8 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	var res struct {
		ErrCode int    `json:"errcode"`
		ErrMsg  string `json:"errmsg"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&res)
	if resp.StatusCode >= 300 || res.ErrCode != 0 {
		return fmt.Errorf("status=%d errcode=%d errmsg=%s", resp.StatusCode, res.ErrCode, res.ErrMsg)
	}
	return nil
}
