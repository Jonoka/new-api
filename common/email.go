package common

import (
	"crypto/tls"
	"encoding/base64"
	"fmt"
	"net"
	"net/smtp"
	"slices"
	"strings"
	"time"
)

func SendEmail(subject string, receiver string, content string) error {
	// Snapshot configuration before network I/O. Never write the fallback sender
	// back into the global options while parallel deliveries are in progress.
	OptionMapRWMutex.RLock()
	server, port := SMTPServer, SMTPPort
	from, account, password, name := SMTPFrom, SMTPAccount, SMTPToken, SystemName
	implicitTLS := SMTPPort == 465 || SMTPSSLEnabled
	login := SMTPForceAuthLogin || isOutlookServer(account) || slices.Contains(EmailLoginAuthServerList, server)
	OptionMapRWMutex.RUnlock()
	if from == "" {
		from = account
	}
	_, domain, ok := strings.Cut(from, "@")
	if !ok || server == "" {
		return fmt.Errorf("invalid SMTP configuration")
	}
	id := fmt.Sprintf("<%d.%s@%s>", time.Now().UnixNano(), GetRandomString(12), domain)
	encodedSubject := fmt.Sprintf("=?UTF-8?B?%s?=", base64.StdEncoding.EncodeToString([]byte(subject)))
	mail := []byte(fmt.Sprintf("To: %s\r\n"+
		"From: %s <%s>\r\n"+
		"Subject: %s\r\n"+
		"Date: %s\r\n"+
		"Message-ID: %s\r\n"+ // 添加 Message-ID 头
		"Content-Type: text/html; charset=UTF-8\r\n\r\n%s\r\n",
		receiver, name, from, encodedSubject, time.Now().Format(time.RFC1123Z), id, content))

	// Bound dialing, greeting, TLS, authentication and DATA with one deadline.
	deadline := time.Now().Add(20 * time.Second)
	dialer := net.Dialer{Deadline: deadline}
	conn, err := dialer.Dial("tcp", fmt.Sprintf("%s:%d", server, port))
	if err != nil {
		return err
	}
	defer conn.Close()
	if err = conn.SetDeadline(deadline); err != nil {
		return err
	}
	config := &tls.Config{ServerName: server}
	if implicitTLS {
		conn = tls.Client(conn, config)
	}
	client, err := smtp.NewClient(conn, server)
	if err != nil {
		return err
	}
	defer client.Close()
	if !implicitTLS {
		if supported, _ := client.Extension("STARTTLS"); supported {
			if err = client.StartTLS(config); err != nil {
				return err
			}
		}
	}
	if account != "" && password != "" {
		auth := smtp.PlainAuth("", account, password, server)
		if login {
			if _, secure := client.TLSConnectionState(); !secure && server != "localhost" && server != "127.0.0.1" {
				return fmt.Errorf("SMTP LOGIN requires TLS")
			}
			auth = LoginAuth(account, password)
		}
		if err = client.Auth(auth); err != nil {
			return err
		}
	}
	if err = client.Mail(from); err != nil {
		return err
	}
	for _, recipient := range strings.Split(receiver, ";") {
		if err = client.Rcpt(recipient); err != nil {
			return err
		}
	}
	w, err := client.Data()
	if err != nil {
		return err
	}
	if _, err = w.Write(mail); err != nil {
		return err
	}
	return w.Close()
}
