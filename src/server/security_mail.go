package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net"
	"net/http"
	"net/mail"
	"net/netip"
	"net/smtp"
	"net/textproto"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/apimgr/timezones/src/config"
	"github.com/apimgr/timezones/src/database"
)

const securityMailTimeout = 10 * time.Second

type securitySMTPConfig struct {
	Host, Username, Password, TLSMode string
	Port                              int
	FromName, FromEmail               string
}

// SendSecurityReportStatusNotice emails a researcher only the report tracking ID and its new triage status.
func SendSecurityReportStatusNotice(ctx context.Context, cfg *config.Config, store *database.Store, dataDir, trackingID, oldStatus, newStatus string) error {
	if cfg == nil || store == nil || oldStatus == newStatus {
		return nil
	}
	instance := &Server{config: cfg, db: store, dataDir: dataDir}
	request := (&http.Request{Header: make(http.Header), Host: cfg.Server.FQDN}).WithContext(ctx)
	settings, enabled := instance.securitySMTPSettings(request)
	if !enabled {
		return nil
	}
	ciphertext, err := store.SecurityReportContactCiphertext(ctx, trackingID)
	if err != nil {
		return err
	}
	if len(ciphertext) == 0 {
		return nil
	}
	key, err := encryptionKey(cfg.Values)
	if err != nil {
		return err
	}
	plaintext, err := decryptStoredContact(ctx, store, trackingID, ciphertext, key)
	if err != nil {
		return err
	}
	defer clear(plaintext)
	var contact struct {
		Email string `json:"email"`
	}
	if err := json.Unmarshal(plaintext, &contact); err != nil {
		return fmt.Errorf("decode encrypted researcher contact: %w", err)
	}
	contact.Email = strings.TrimSpace(contact.Email)
	parsed, err := mail.ParseAddress(contact.Email)
	if err != nil || parsed.Address != contact.Email {
		return nil
	}
	plain := fmt.Sprintf("The status of security report %s changed from %s to %s.\r\n\r\nThis notice contains no report details. Use the original status link to view the current triage information.", trackingID, oldStatus, newStatus)
	htmlBody := "<p>The status of security report <code>" + html.EscapeString(trackingID) + "</code> changed from <strong>" + html.EscapeString(oldStatus) + "</strong> to <strong>" + html.EscapeString(newStatus) + "</strong>.</p><p>This notice contains no report details. Use the original status link to view the current triage information.</p>"
	message, err := securityMailMessage(settings, contact.Email, "Security report status updated "+trackingID, plain, htmlBody, "", nil)
	if err != nil {
		return err
	}
	return sendSecuritySMTP(settings, contact.Email, message)
}

type base64LineWriter struct {
	writer io.Writer
	column int
}

func (writer *base64LineWriter) Write(value []byte) (int, error) {
	written := 0
	for _, current := range value {
		if writer.column == 76 {
			if _, err := io.WriteString(writer.writer, "\r\n"); err != nil {
				return written, err
			}
			writer.column = 0
		}
		if _, err := writer.writer.Write([]byte{current}); err != nil {
			return written, err
		}
		writer.column++
		written++
	}
	return written, nil
}

func (s *Server) securitySMTPSettings(r *http.Request) (securitySMTPConfig, bool) {
	settings := securitySMTPConfig{
		Host:      strings.TrimSpace(configStringAt(s.config.Values, "server", "notifications", "email", "smtp", "host")),
		Username:  configStringAt(s.config.Values, "server", "notifications", "email", "smtp", "username"),
		Password:  configStringAt(s.config.Values, "server", "notifications", "email", "smtp", "password"),
		TLSMode:   strings.ToLower(strings.TrimSpace(configStringAt(s.config.Values, "server", "notifications", "email", "smtp", "tls"))),
		FromName:  strings.TrimSpace(configStringAt(s.config.Values, "server", "notifications", "email", "from", "name")),
		FromEmail: strings.TrimSpace(configStringAt(s.config.Values, "server", "notifications", "email", "from", "email")),
	}
	if port, ok := configValueAt(s.config.Values, "server", "notifications", "email", "smtp", "port").(int); ok {
		settings.Port = port
	}
	if settings.Host == "" {
		return settings, false
	}
	if settings.Port < 1 || settings.Port > 65535 {
		settings.Port = 587
	}
	if settings.TLSMode == "" {
		settings.TLSMode = "auto"
	}
	if settings.TLSMode != "auto" && settings.TLSMode != "starttls" && settings.TLSMode != "tls" && settings.TLSMode != "none" {
		settings.TLSMode = "auto"
	}
	if settings.FromName == "" {
		settings.FromName = configStringAt(s.config.Values, "server", "branding", "title")
	}
	if settings.FromName == "" {
		settings.FromName = "Timezones API"
	}
	if len(settings.FromName) > 255 || strings.ContainsAny(settings.FromName, "\r\n") {
		return settings, false
	}
	if settings.FromEmail == "" {
		host, err := neturlHost(s.buildURL(r, ""))
		if err != nil || host == "" || strings.EqualFold(host, "localhost") {
			return settings, false
		}
		settings.FromEmail = "no-reply@" + host
	}
	parsedFrom, err := mail.ParseAddress(settings.FromEmail)
	if err != nil || parsedFrom.Address != settings.FromEmail || strings.ContainsAny(settings.FromEmail+settings.FromName, "\r\n") {
		return settings, false
	}
	return settings, true
}

func configValueAt(values map[string]any, path ...string) any {
	var value any = values
	for _, key := range path {
		object, ok := value.(map[string]any)
		if !ok {
			return nil
		}
		value, ok = object[key]
		if !ok {
			return nil
		}
	}
	return value
}

func neturlHost(value string) (string, error) {
	parsed, err := url.Parse(value)
	if err != nil {
		return "", err
	}
	return parsed.Hostname(), nil
}

func (s *Server) sendSecurityReportEmails(r *http.Request, trackingID, statusToken string, encryptedBody []byte, researcherEmail, researcherGPG string) (bool, bool) {
	settings, enabled := s.securitySMTPSettings(r)
	if !enabled {
		return false, false
	}
	maintainer := strings.TrimSpace(configStringAt(s.config.Values, "server", "contact", "security", "email"))
	if maintainer == "" {
		maintainer = strings.TrimSpace(configStringAt(s.config.Values, "server", "contact", "admin", "email"))
	}
	if parsed, err := mail.ParseAddress(maintainer); err != nil || parsed.Address != maintainer {
		maintainer = ""
	}
	notified := false
	if maintainer != "" {
		algorithm := "AES-256-GCM"
		filename := "report.enc"
		var message []byte
		var err error
		if bytes.HasPrefix(encryptedBody, []byte("-----BEGIN PGP MESSAGE-----")) {
			algorithm, filename = "OpenPGP", "report.pgp.asc"
		}
		plain := fmt.Sprintf("A security report was received.\r\nTracking ID: %s\r\n\r\nThe report body is encrypted with %s and attached as %s.", trackingID, algorithm, filename)
		htmlBody := "<p>A security report was received.</p><p>Tracking ID: <code>" + html.EscapeString(trackingID) + "</code></p><p>The report body is attached in encrypted form using " + html.EscapeString(algorithm) + ".</p>"
		if algorithm == "OpenPGP" {
			unlock := s.LockSecurityPGPKeypair()
			projectKey, _, keyErr := s.loadSecurityPGPKeypair()
			if keyErr != nil {
				unlock()
				return false, false
			}
			message, err = securityPGPEncryptedMailMessage(settings, maintainer, "Encrypted security report "+trackingID, plain, htmlBody, filename, encryptedBody, projectKey)
			unlock()
		} else {
			message, err = securityMailMessage(settings, maintainer, "Encrypted security report "+trackingID, plain, htmlBody, filename, encryptedBody)
		}
		if err == nil {
			err = sendSecuritySMTP(settings, maintainer, message)
		}
		notified = err == nil
	}
	acknowledged := false
	{
		statusURL := s.buildURL(r, "/server/security/report/"+trackingID) + "?token=" + url.QueryEscape(statusToken)
		plain := fmt.Sprintf("We received your security report.\r\nTracking ID: %s\r\nStatus: %s\r\nThis link is available once per UTC day and stops working 30 days after the report is closed.", trackingID, statusURL)
		htmlBody := "<p>We received your security report.</p><p>Tracking ID: <code>" + html.EscapeString(trackingID) + "</code></p><p><a href=\"" + html.EscapeString(statusURL) + "\">View report status</a></p><p>This link is available once per UTC day and stops working 30 days after the report is closed.</p>"
		if strings.TrimSpace(researcherGPG) != "" {
			if recipient, parseErr := parseResearcherPGP(researcherGPG); parseErr == nil {
				var signer *openpgp.Entity
				if projectKey, _, keyErr := s.loadSecurityPGPKeypair(); keyErr == nil {
					signer = projectKey
				}
				if encrypted, encryptErr := encryptSecurityPGP(recipient, signer, []byte(plain)); encryptErr == nil {
					plain, htmlBody = string(encrypted), html.EscapeString(string(encrypted))
				} else {
					plain = ""
				}
			} else {
				plain = ""
			}
		}
		if plain == "" {
			return notified, false
		}
		message, err := securityMailMessage(settings, researcherEmail, "Security report received "+trackingID, plain, htmlBody, "", nil)
		if err == nil {
			err = sendSecuritySMTP(settings, researcherEmail, message)
		}
		acknowledged = err == nil
	}
	return notified, acknowledged
}

func securityPGPEncryptedMailMessage(settings securitySMTPConfig, recipient, subject, plain, htmlBody, attachmentName string, attachment []byte, signer *openpgp.Entity) ([]byte, error) {
	innerMessage, err := securityMailMessage(settings, recipient, subject, plain, htmlBody, attachmentName, attachment)
	if err != nil {
		return nil, err
	}
	sections := bytes.SplitN(innerMessage, []byte("\r\n\r\n"), 2)
	if len(sections) != 2 {
		return nil, fmt.Errorf("invalid inner security message")
	}
	var entityHeaders []string
	for _, line := range strings.Split(string(sections[0]), "\r\n") {
		lower := strings.ToLower(line)
		if strings.HasPrefix(lower, "mime-version:") || strings.HasPrefix(lower, "content-type:") {
			entityHeaders = append(entityHeaders, line)
		}
	}
	if len(entityHeaders) != 2 {
		return nil, fmt.Errorf("missing inner security MIME headers")
	}
	entity := []byte(strings.Join(entityHeaders, "\r\n") + "\r\n\r\n")
	entity = append(entity, sections[1]...)
	encrypted, err := encryptSecurityPGP(signer, signer, entity)
	if err != nil {
		return nil, err
	}
	parsedRecipient, err := mail.ParseAddress(recipient)
	if err != nil || parsedRecipient.Address != recipient || strings.ContainsAny(recipient+subject, "\r\n") || strings.TrimSpace(subject) == "" {
		return nil, fmt.Errorf("invalid security mail headers")
	}
	messageIDBytes := make([]byte, 16)
	if _, err := rand.Read(messageIDBytes); err != nil {
		return nil, err
	}
	host := "localhost"
	if index := strings.LastIndexByte(settings.FromEmail, '@'); index >= 0 && index+1 < len(settings.FromEmail) {
		host = settings.FromEmail[index+1:]
	}
	message := &bytes.Buffer{}
	fmt.Fprintf(message, "From: %s\r\nTo: %s\r\nSubject: %s\r\nDate: %s\r\nMessage-ID: <%s@%s>\r\nMIME-Version: 1.0\r\nAuto-Submitted: auto-generated\r\n", (&mail.Address{Name: settings.FromName, Address: settings.FromEmail}).String(), parsedRecipient.String(), mime.QEncoding.Encode("UTF-8", subject), time.Now().Format(time.RFC1123Z), hex.EncodeToString(messageIDBytes), host)
	writer := multipart.NewWriter(message)
	if err := writer.SetBoundary(randomBoundary()); err != nil {
		return nil, err
	}
	fmt.Fprintf(message, "Content-Type: multipart/encrypted; protocol=\"application/pgp-encrypted\"; boundary=%q\r\n\r\n", writer.Boundary())
	versionPart, err := writer.CreatePart(textproto.MIMEHeader{"Content-Type": {"application/pgp-encrypted"}})
	if err != nil {
		return nil, err
	}
	if _, err := io.WriteString(versionPart, "Version: 1\r\n"); err != nil {
		return nil, err
	}
	dataHeaders := textproto.MIMEHeader{}
	dataHeaders.Set("Content-Type", "application/octet-stream; name=\"encrypted.asc\"")
	dataHeaders.Set("Content-Transfer-Encoding", "7bit")
	dataHeaders.Set("Content-Disposition", "inline; filename=\"encrypted.asc\"")
	dataPart, err := writer.CreatePart(dataHeaders)
	if err != nil {
		return nil, err
	}
	if _, err := dataPart.Write(encrypted); err != nil {
		return nil, err
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	return message.Bytes(), nil
}

func securityMailMessage(settings securitySMTPConfig, recipient, subject, plain, htmlBody, attachmentName string, attachment []byte) ([]byte, error) {
	parsedRecipient, err := mail.ParseAddress(recipient)
	if err != nil || parsedRecipient.Address != recipient || strings.ContainsAny(recipient+subject, "\r\n") || strings.TrimSpace(subject) == "" {
		return nil, fmt.Errorf("invalid security mail headers")
	}
	messageIDBytes := make([]byte, 16)
	if _, err := rand.Read(messageIDBytes); err != nil {
		return nil, err
	}
	host := "localhost"
	if index := strings.LastIndexByte(settings.FromEmail, '@'); index >= 0 && index+1 < len(settings.FromEmail) {
		host = settings.FromEmail[index+1:]
	}
	from := (&mail.Address{Name: settings.FromName, Address: settings.FromEmail}).String()
	message := &bytes.Buffer{}
	fmt.Fprintf(message, "From: %s\r\nTo: %s\r\nSubject: %s\r\nDate: %s\r\nMessage-ID: <%s@%s>\r\nMIME-Version: 1.0\r\nAuto-Submitted: auto-generated\r\n", from, parsedRecipient.String(), mime.QEncoding.Encode("UTF-8", subject), time.Now().Format(time.RFC1123Z), hex.EncodeToString(messageIDBytes), host)
	if attachmentName == "" {
		writer := multipart.NewWriter(message)
		fmt.Fprintf(message, "Content-Type: multipart/alternative; boundary=%q\r\n\r\n", writer.Boundary())
		if err := writeAlternativeParts(writer, plain, htmlBody); err != nil {
			return nil, err
		}
		if err := writer.Close(); err != nil {
			return nil, err
		}
		return message.Bytes(), nil
	}
	mixed := multipart.NewWriter(message)
	fmt.Fprintf(message, "Content-Type: multipart/mixed; boundary=%q\r\n\r\n", mixed.Boundary())
	altBoundary := randomBoundary()
	alternative, err := mixed.CreatePart(textproto.MIMEHeader{"Content-Type": {"multipart/alternative; boundary=\"" + altBoundary + "\""}})
	if err != nil {
		return nil, err
	}
	altWriter := multipart.NewWriter(alternative)
	if err := altWriter.SetBoundary(altBoundary); err != nil {
		return nil, err
	}
	if err := writeAlternativeParts(altWriter, plain, htmlBody); err != nil {
		return nil, err
	}
	if err := altWriter.Close(); err != nil {
		return nil, err
	}
	attachmentHeader := textproto.MIMEHeader{}
	attachmentHeader.Set("Content-Type", "application/octet-stream; name=\""+attachmentName+"\"")
	attachmentHeader.Set("Content-Transfer-Encoding", "base64")
	attachmentHeader.Set("Content-Disposition", "attachment; filename=\""+attachmentName+"\"")
	attachmentPart, err := mixed.CreatePart(attachmentHeader)
	if err != nil {
		return nil, err
	}
	wrappedAttachment := &base64LineWriter{writer: attachmentPart}
	encoder := base64.NewEncoder(base64.StdEncoding, wrappedAttachment)
	if _, err := encoder.Write(attachment); err != nil {
		return nil, err
	}
	if err := encoder.Close(); err != nil {
		return nil, err
	}
	if wrappedAttachment.column != 0 {
		if _, err := io.WriteString(attachmentPart, "\r\n"); err != nil {
			return nil, err
		}
	}
	if err := mixed.Close(); err != nil {
		return nil, err
	}
	return message.Bytes(), nil
}

func writeAlternativeParts(writer *multipart.Writer, plain, htmlBody string) error {
	plainPart, err := writer.CreatePart(textproto.MIMEHeader{"Content-Type": {"text/plain; charset=UTF-8"}, "Content-Transfer-Encoding": {"quoted-printable"}})
	if err != nil {
		return err
	}
	plainWriter := quotedprintable.NewWriter(plainPart)
	if _, err := io.WriteString(plainWriter, plain); err != nil {
		return err
	}
	if err := plainWriter.Close(); err != nil {
		return err
	}
	htmlPart, err := writer.CreatePart(textproto.MIMEHeader{"Content-Type": {"text/html; charset=UTF-8"}, "Content-Transfer-Encoding": {"quoted-printable"}})
	if err != nil {
		return err
	}
	htmlWriter := quotedprintable.NewWriter(htmlPart)
	if _, err := io.WriteString(htmlWriter, htmlBody); err != nil {
		return err
	}
	return htmlWriter.Close()
}

func randomBoundary() string {
	value := make([]byte, 12)
	if _, err := rand.Read(value); err != nil {
		return "security-alternative-boundary"
	}
	return hex.EncodeToString(value)
}

func sendSecuritySMTP(settings securitySMTPConfig, recipient string, message []byte) error {
	ctx, cancel := context.WithTimeout(context.Background(), securityMailTimeout)
	defer cancel()
	address := net.JoinHostPort(settings.Host, strconv.Itoa(settings.Port))
	dialer := &net.Dialer{Timeout: securityMailTimeout}
	connection, err := dialer.DialContext(ctx, "tcp", address)
	if err != nil {
		return err
	}
	defer connection.Close()
	_ = connection.SetDeadline(time.Now().Add(securityMailTimeout))
	mode := settings.TLSMode
	implicitTLS := mode == "tls" || mode == "auto" && settings.Port == 465
	tlsEstablished := false
	if implicitTLS {
		secure := tls.Client(connection, smtpTLSConfig(settings.Host))
		if err := secure.HandshakeContext(ctx); err != nil {
			return err
		}
		connection, tlsEstablished = secure, true
	}
	client, err := smtp.NewClient(connection, settings.Host)
	if err != nil {
		return err
	}
	defer client.Close()
	if mode == "starttls" || mode == "auto" && !implicitTLS {
		if supported, _ := client.Extension("STARTTLS"); supported {
			if err := client.StartTLS(smtpTLSConfig(settings.Host)); err != nil {
				return err
			}
			tlsEstablished = true
		} else if mode != "none" || settings.Username != "" || settings.Password != "" {
			return fmt.Errorf("SMTP relay does not offer required STARTTLS")
		}
	}
	if mode == "tls" && !tlsEstablished {
		return fmt.Errorf("SMTP TLS was not established")
	}
	if settings.Username != "" || settings.Password != "" {
		if !tlsEstablished {
			return fmt.Errorf("SMTP authentication requires TLS")
		}
		if err := client.Auth(smtp.PlainAuth("", settings.Username, settings.Password, settings.Host)); err != nil {
			return err
		}
	}
	from, err := mail.ParseAddress(settings.FromEmail)
	if err != nil {
		return err
	}
	to, err := mail.ParseAddress(recipient)
	if err != nil {
		return err
	}
	if err := client.Mail(from.Address); err != nil {
		return err
	}
	if err := client.Rcpt(to.Address); err != nil {
		return err
	}
	data, err := client.Data()
	if err != nil {
		return err
	}
	if _, err := data.Write(message); err != nil {
		_ = data.Close()
		return err
	}
	if err := data.Close(); err != nil {
		return err
	}
	return client.Quit()
}

func smtpTLSConfig(host string) *tls.Config {
	config := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: host}
	if address, err := netip.ParseAddr(host); err == nil && isSMTPPrivateAddress(address) {
		// AI.md permits relaxed certificate verification only for a configured private IP literal.
		config.InsecureSkipVerify = true
	}
	return config
}

func isSMTPPrivateAddress(address netip.Addr) bool {
	address = address.Unmap()
	if address.IsPrivate() || address.IsLoopback() || address.IsLinkLocalUnicast() {
		return true
	}
	shared, _ := netip.ParsePrefix("100.64.0.0/10")
	return shared.Contains(address)
}
