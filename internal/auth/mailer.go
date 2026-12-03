package auth

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/smtp"
	"os"
	"strings"
	"time"
)

// ErrMailerNotConfigured is returned when attempting to send email without SMTP or Resend configured.
var ErrMailerNotConfigured = errors.New("email service is not configured")

// MailConfig controls outgoing verification emails via Resend API or SMTP.
type MailConfig struct {
	ResendAPIKey string
	ResendURL    string // defaults to https://api.resend.com/emails
	Host         string
	Port         string
	Username     string
	Password     string
	From         string
	UseTLS       bool
}

// Mailer dispatches real transactional verification emails when configured.
type Mailer struct {
	cfg        MailConfig
	httpClient *http.Client
}

// NewMailer builds a Mailer from explicit MailConfig.
func NewMailer(cfg MailConfig) *Mailer {
	if cfg.Port == "" {
		cfg.Port = "587"
	}
	if cfg.ResendURL == "" {
		cfg.ResendURL = "https://api.resend.com/emails"
	}
	if cfg.From == "" {
		cfg.From = cfg.Username
	}
	return &Mailer{
		cfg:        cfg,
		httpClient: &http.Client{Timeout: 10 * time.Second},
	}
}

// NewMailerFromEnv constructs a Mailer from ZENO_RESEND_* or ZENO_SMTP_* environment variables.
func NewMailerFromEnv() *Mailer {
	port := strings.TrimSpace(os.Getenv("ZENO_SMTP_PORT"))
	if port == "" {
		port = "587"
	}
	useTLS := strings.EqualFold(os.Getenv("ZENO_SMTP_TLS"), "true") || port == "465"
	from := strings.TrimSpace(os.Getenv("ZENO_RESEND_FROM"))
	if from == "" {
		from = strings.TrimSpace(os.Getenv("ZENO_SMTP_FROM"))
	}
	user := strings.TrimSpace(os.Getenv("ZENO_SMTP_USER"))
	if from == "" {
		from = user
	}
	return NewMailer(MailConfig{
		ResendAPIKey: strings.TrimSpace(os.Getenv("ZENO_RESEND_API_KEY")),
		Host:         strings.TrimSpace(os.Getenv("ZENO_SMTP_HOST")),
		Port:         port,
		Username:     user,
		Password:     os.Getenv("ZENO_SMTP_PASS"),
		From:         from,
		UseTLS:       useTLS,
	})
}

// Configured reports whether a real outbound email provider (Resend or SMTP) is configured.
func (m *Mailer) Configured() bool {
	if m == nil {
		return false
	}
	if m.cfg.ResendAPIKey != "" && m.cfg.From != "" {
		return true
	}
	return m.cfg.Host != "" && m.cfg.From != ""
}

// SendVerificationCode sends a real 6-digit registration email via Resend or SMTP.
func (m *Mailer) SendVerificationCode(toEmail, code string) error {
	if !m.Configured() {
		return ErrMailerNotConfigured
	}
	subject := fmt.Sprintf("【Zeno】你的注册验证码：%s", code)
	textBody := fmt.Sprintf("你好，\n\n你正在注册 Zeno 账号，邮箱验证码为：%s\n\n验证码 10 分钟内有效。如果不是你本人操作，请忽略此邮件。\n", code)

	if m.cfg.ResendAPIKey != "" {
		return m.sendViaResend(toEmail, subject, textBody)
	}
	return m.sendViaSMTP(toEmail, subject, textBody)
}

func (m *Mailer) sendViaResend(toEmail, subject, textBody string) error {
	payload, _ := json.Marshal(map[string]any{
		"from":    m.cfg.From,
		"to":      []string{toEmail},
		"subject": subject,
		"text":    textBody,
	})
	req, err := http.NewRequest(http.MethodPost, m.cfg.ResendURL, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+m.cfg.ResendAPIKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := m.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("resend status %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return nil
}

func (m *Mailer) sendViaSMTP(toEmail, subject, textBody string) error {
	headers := fmt.Sprintf("From: %s\r\nTo: %s\r\nSubject: %s\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=UTF-8\r\n\r\n",
		m.cfg.From, toEmail, subject)
	msg := []byte(headers + textBody)

	addr := net.JoinHostPort(m.cfg.Host, m.cfg.Port)
	var auth smtp.Auth
	if m.cfg.Username != "" {
		auth = smtp.PlainAuth("", m.cfg.Username, m.cfg.Password, m.cfg.Host)
	}

	if m.cfg.UseTLS && m.cfg.Port == "465" {
		conn, err := tls.Dial("tcp", addr, &tls.Config{ServerName: m.cfg.Host, MinVersion: tls.VersionTLS12})
		if err != nil {
			return err
		}
		client, err := smtp.NewClient(conn, m.cfg.Host)
		if err != nil {
			_ = conn.Close()
			return err
		}
		defer client.Close()
		if auth != nil {
			if err := client.Auth(auth); err != nil {
				return err
			}
		}
		if err := client.Mail(m.cfg.From); err != nil {
			return err
		}
		if err := client.Rcpt(toEmail); err != nil {
			return err
		}
		w, err := client.Data()
		if err != nil {
			return err
		}
		if _, err := w.Write(msg); err != nil {
			return err
		}
		if err := w.Close(); err != nil {
			return err
		}
		return client.Quit()
	}

	return smtp.SendMail(addr, auth, m.cfg.From, []string{toEmail}, msg)
}
