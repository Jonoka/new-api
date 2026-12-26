package sora

import (
	"context"
	"errors"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/tidwall/gjson"
)

const (
	CangyuanLegacy = "sd27-seedance-2.0-fast"
	CangyuanPinned = "dreamina-seedance-2.0-fast@ID70376"
)

func validReference(ctx context.Context, raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Hostname() == "" || u.Fragment != "" ||
		strings.ContainsAny(u.Host, "%\\") || (u.Port() != "" && u.Port() != "443") {
		return false
	}
	host := u.Hostname()
	if net.ParseIP(host) == nil && !strings.Contains(host, ".") {
		return false
	}
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil || len(ips) == 0 {
		return false
	}
	protection := common.SSRFProtection{}
	for _, addr := range ips {
		if !addr.IP.IsGlobalUnicast() || !protection.IsIPAccessAllowed(addr.IP) {
			return false
		}
	}
	return true
}

// Validate exact field names before mapping. Never forward client routing hints.
func CangyuanBody(ctx context.Context, raw []byte, alias, target string) ([]byte, error) {
	if alias == "" || strings.Contains(alias, "@") || (target != CangyuanLegacy && target != CangyuanPinned) {
		return nil, errors.New("unsupported video model")
	}
	if !gjson.ValidBytes(raw) || !gjson.ParseBytes(raw).IsObject() {
		return nil, errors.New("expected a JSON object")
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	fields := make(map[string]any)
	duration := 0
	limits := map[string]int{"reference_image_urls": 9, "reference_videos": 3, "reference_audios": 3}
	valid := true
	gjson.ParseBytes(raw).ForEach(func(key, value gjson.Result) bool {
		name := key.String()
		if _, duplicate := fields[name]; duplicate || value.Type == gjson.Null {
			valid = false
			return false
		}
		fields[name] = value.Value()
		switch name {
		case "model":
			valid = value.Type == gjson.String && value.String() == alias
		case "prompt":
			valid = value.Type == gjson.String && strings.TrimSpace(value.String()) != ""
		case "duration", "seconds":
			seconds := value.Raw
			if value.Type == gjson.String {
				seconds = value.String()
			}
			n, err := strconv.Atoi(seconds)
			valid = err == nil && (value.Type == gjson.Number || (name == "seconds" && value.Type == gjson.String)) &&
				n >= 4 && n <= 15 && (duration == 0 || duration == n)
			duration = n
		case "resolution":
			valid = value.String() == "720p"
		case "aspect_ratio":
			switch value.String() {
			case "21:9", "16:9", "4:3", "1:1", "3:4", "9:16":
			default:
				valid = false
			}
		case "reference_image_urls", "reference_videos", "reference_audios":
			valid = value.IsArray() && len(value.Array()) <= limits[name]
			if valid {
				for _, ref := range value.Array() {
					if ref.Type != gjson.String || !validReference(ctx, ref.String()) {
						valid = false
						break
					}
				}
			}
		default:
			valid = false
		}
		return valid
	})
	if !valid || duration == 0 || fields["model"] == nil || fields["prompt"] == nil {
		return nil, errors.New("invalid video fields, duration, resolution or references")
	}
	delete(fields, "seconds")
	fields["duration"] = duration
	fields["model"] = target
	return common.Marshal(fields)
}
