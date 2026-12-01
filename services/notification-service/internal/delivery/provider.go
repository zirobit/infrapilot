// Package delivery sends transition notifications using bounded, authenticated provider transports.
package delivery

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/mail"
	"net/smtp"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel"

	"github.com/bytepharaoh/infrapilot/pkg/ssrf"
)

// ErrRejected identifies provider failures that cannot be corrected by retrying the same task.
var ErrRejected = errors.New("notification rejected")

// Notification is the public signed webhook schema. All providers use the same delivery identity.
type Notification struct {
	DeliveryID     string    `json:"delivery_id"`
	OrganizationID string    `json:"organization_id"`
	ProjectID      string    `json:"project_id"`
	ResourceID     string    `json:"resource_id"`
	IncidentID     string    `json:"incident_id"`
	CheckID        string    `json:"check_id"`
	State          string    `json:"state"`
	Revision       uint64    `json:"revision"`
	ChangedAt      time.Time `json:"changed_at"`
}

// Channel holds the immutable route selected for a task.
type Channel struct {
	ID                uuid.UUID
	Kind, Destination string
}

// SMTP supplies infrastructure-managed TLS relay credentials.
type SMTP struct{ Address, From, User, Password, CAFile string }

// Providers reads channel-scoped credentials from projected secrets.
type Providers struct {
	client  *http.Client
	secrets string
	smtp    SMTP
}

// New constructs bounded provider clients with an SSRF-safe HTTP transport.
func New(policy ssrf.Policy, secrets string, relay SMTP) *Providers {
	transport := &http.Transport{DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		// net/http detaches the context for reusable connections. Bound each SSRF-safe dial independently.
		ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		return policy.DialContext(ctx, network, addr)
	}, TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12}, MaxIdleConns: 32, MaxConnsPerHost: 8, IdleConnTimeout: 30 * time.Second, TLSHandshakeTimeout: 3 * time.Second, ResponseHeaderTimeout: 4 * time.Second}
	return &Providers{client: &http.Client{Transport: transport, Timeout: 6 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, secrets: secrets, smtp: relay}
}

var chatID = regexp.MustCompile(`^(-?\d{1,20}|@[a-zA-Z0-9_]{5,32})$`)

// ValidDestination validates the public routing metadata. Slack credentials live entirely in the Secret.
func ValidDestination(kind, target string) bool {
	if len(target) > 2048 || strings.ContainsAny(target, "\r\n") {
		return false
	}
	switch kind {
	case "email":
		a, err := mail.ParseAddress(target)
		return err == nil && a.Address == target
	case "slack":
		return target == ""
	case "telegram":
		return chatID.MatchString(target)
	case "webhook":
		u, err := url.ParseRequestURI(target)
		return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && u.Fragment == "" && u.RawQuery == ""
	}
	return false
}

// Send returns sanitized errors. Provider URLs and response bodies may contain credentials.
func (p *Providers) Send(ctx context.Context, ch Channel, n Notification) error {
	ctx, span := otel.Tracer("notification-service").Start(ctx, "notifications.send."+ch.Kind)
	defer span.End()
	if !ValidDestination(ch.Kind, ch.Destination) {
		return ErrRejected
	}
	text := fmt.Sprintf("InfraPilot incident %s is %s (revision %d). Resource %s, check %s.", n.IncidentID, n.State, n.Revision, n.ResourceID, n.CheckID)
	if ch.Kind == "email" {
		return p.email(ctx, ch.Destination, n.DeliveryID, text)
	}
	org, orgErr := uuid.Parse(n.OrganizationID)
	project, projectErr := uuid.Parse(n.ProjectID)
	if orgErr != nil || projectErr != nil || ch.ID == uuid.Nil {
		return ErrRejected
	}
	credential, err := os.ReadFile(filepath.Join(p.secrets, strings.Join([]string{org.String(), project.String(), ch.ID.String(), ch.Kind}, "."))) // #nosec G304 -- UUID components and allow-listed provider.
	if err != nil {
		return errors.New("channel credential unavailable")
	}
	secret := strings.TrimSpace(string(credential))
	if secret == "" {
		return errors.New("channel credential empty")
	}
	address := ch.Destination
	var payload any = n
	switch ch.Kind {
	case "slack":
		u, parseErr := url.Parse(secret)
		if parseErr != nil || u.Scheme != "https" || u.Host != "hooks.slack.com" || u.User != nil || !strings.HasPrefix(u.Path, "/services/") {
			return errors.New("invalid Slack credential")
		}
		address = secret
		payload = map[string]string{"text": text}
	case "telegram":
		if strings.ContainsAny(secret, "/?#@\r\n") {
			return errors.New("invalid Telegram credential")
		}
		address = "https://api.telegram.org/bot" + secret + "/sendMessage"
		payload = map[string]string{"chat_id": ch.Destination, "text": text}
	case "webhook":
		if len(secret) < 32 {
			return errors.New("webhook secret too short")
		}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("encode notification: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, address, bytes.NewReader(body))
	if err != nil {
		return ErrRejected
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-InfraPilot-Delivery-Id", n.DeliveryID)
	if ch.Kind == "webhook" {
		mac := hmac.New(sha256.New, []byte(secret))
		_, _ = mac.Write(body)
		req.Header.Set("X-InfraPilot-Signature", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return errors.New("notification provider unreachable")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		switch ch.Kind {
		case "slack":
			reply, readErr := io.ReadAll(io.LimitReader(resp.Body, 16))
			if readErr != nil || strings.TrimSpace(string(reply)) != "ok" {
				return errors.New("slack response did not confirm delivery")
			}
		case "telegram":
			var reply struct {
				OK     bool `json:"ok"`
				Result struct {
					MessageID int64 `json:"message_id"`
				} `json:"result"`
			}
			if decodeErr := json.NewDecoder(io.LimitReader(resp.Body, 65536)).Decode(&reply); decodeErr != nil || !reply.OK || reply.Result.MessageID <= 0 {
				return errors.New("telegram response did not confirm delivery")
			}
		default:
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		}
		return nil
	}
	if resp.StatusCode == http.StatusRequestTimeout || resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
		return fmt.Errorf("provider HTTP %d", resp.StatusCode)
	}
	return fmt.Errorf("%w: HTTP %d", ErrRejected, resp.StatusCode)
}

func (p *Providers) email(ctx context.Context, recipient, id, text string) error {
	host, _, err := net.SplitHostPort(p.smtp.Address)
	if err != nil || !ValidDestination("email", p.smtp.From) {
		return errors.New("SMTP relay configuration invalid")
	}
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	tlsConfig := &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}
	if p.smtp.CAFile != "" {
		ca, readErr := os.ReadFile(p.smtp.CAFile) // #nosec G304 -- operator-configured relay trust anchor.
		roots := x509.NewCertPool()
		if readErr != nil || !roots.AppendCertsFromPEM(ca) {
			return errors.New("SMTP trust anchor invalid")
		}
		tlsConfig.RootCAs = roots
	}
	d := tls.Dialer{Config: tlsConfig}
	conn, err := d.DialContext(ctx, "tcp", p.smtp.Address)
	if err != nil {
		return errors.New("SMTP relay unavailable")
	}
	defer func() { _ = conn.Close() }()
	deadline, _ := ctx.Deadline()
	if err = conn.SetDeadline(deadline); err != nil {
		return errors.New("SMTP deadline failed")
	}
	c, err := smtp.NewClient(conn, host)
	if err != nil {
		return errors.New("SMTP greeting failed")
	}
	defer func() { _ = c.Close() }()
	if p.smtp.User != "" {
		if err = c.Auth(smtp.PlainAuth("", p.smtp.User, p.smtp.Password, host)); err != nil {
			return errors.New("SMTP authentication failed")
		}
	}
	if err = c.Mail(p.smtp.From); err != nil {
		return classifySMTP(err)
	}
	if err = c.Rcpt(recipient); err != nil {
		return classifySMTP(err)
	}
	w, err := c.Data()
	if err != nil {
		return classifySMTP(err)
	}
	body := "From: " + p.smtp.From + "\r\nTo: " + recipient + "\r\nSubject: InfraPilot incident update\r\nDate: " + time.Now().UTC().Format(time.RFC1123Z) + "\r\nMessage-ID: <" + id + "@infrapilot>\r\n\r\n" + text + "\r\n"
	if _, err = io.WriteString(w, body); err != nil {
		return errors.New("SMTP write failed")
	}
	if err = w.Close(); err != nil {
		return classifySMTP(err)
	}
	return nil
}

func classifySMTP(err error) error {
	// SMTP status is safe to retain. The provider's free-form text is not.
	raw := err.Error()
	if len(raw) >= 3 {
		if code, parseErr := strconv.Atoi(raw[:3]); parseErr == nil && code >= 500 && code <= 599 {
			return fmt.Errorf("%w: SMTP %d", ErrRejected, code)
		}
	}
	return errors.New("SMTP request failed")
}
