package cangyuanaudio

import (
	"bytes"
	"context"
	"encoding/binary"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/tcolgate/mp3"
)

var speechMIME = map[string]string{
	"wav": "audio/wav", "mp3": "audio/mpeg", "opus": "audio/ogg", "pcm": "audio/pcm",
}

var uploadMIME = map[string]string{
	"wav": "audio/wav", "mp3": "audio/mpeg", "ogg": "audio/ogg", "pcm": "audio/pcm",
	"m4a": "audio/mp4", "flac": "audio/flac", "webm": "audio/webm",
}

func (c *Client) fetch(ctx context.Context, rawURL, format string) ([]byte, error) {
	u, err := url.Parse(rawURL)
	if err != nil || !secureOrigin(u) || !c.resultHosts[strings.ToLower(u.Hostname())] || speechMIME[format] == "" {
		return nil, ErrArtifact
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, ErrArtifact
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, ErrArtifact
	}
	defer resp.Body.Close()
	contentType, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if resp.StatusCode != http.StatusOK || err != nil || !validMIME(contentType, format) ||
		resp.ContentLength > maxAudio || resp.Header.Get("Content-Encoding") != "" {
		return nil, ErrArtifact
	}
	data, ok := readBounded(resp.Body, maxAudio)
	if !ok || !audioMatches(data, format) {
		return nil, ErrArtifact
	}
	return data, nil
}

func validMIME(contentType, format string) bool {
	if contentType == speechMIME[format] {
		return true
	}
	switch format {
	case "wav":
		return contentType == "audio/x-wav" || contentType == "audio/wave"
	case "mp3":
		return contentType == "audio/mp3"
	case "opus":
		return contentType == "audio/opus" || contentType == "application/ogg"
	case "pcm":
		return contentType == "audio/l16" || contentType == "audio/x-pcm"
	}
	return false
}

func audioMatches(data []byte, format string) bool {
	if len(data) == 0 {
		return false
	}
	switch format {
	case "wav":
		return validWAV(data)
	case "mp3":
		var frame mp3.Frame
		var skipped int
		return mp3.NewDecoder(bytes.NewReader(data)).Decode(&frame, &skipped) == nil &&
			(skipped == 0 || bytes.HasPrefix(data, []byte("ID3")))
	case "ogg", "opus":
		if len(data) < 48 || string(data[:5]) != "OggS\x00" {
			return false
		}
		first := 27 + int(data[26])
		if first+8 > len(data) {
			return false
		}
		if format == "ogg" {
			return true
		}
		return string(data[first:first+8]) == "OpusHead" && len(data) > first+19 &&
			bytes.Contains(data[first+19:], []byte("OggS\x00"))
	case "m4a":
		return len(data) > 16 && string(data[4:8]) == "ftyp"
	case "webm":
		return len(data) > 8 && bytes.HasPrefix(data, []byte{0x1a, 0x45, 0xdf, 0xa3})
	case "flac":
		return len(data) > 42 && string(data[:4]) == "fLaC"
	case "pcm":
		// Raw 16-bit PCM has no signature. Reject obvious error pages and
		// containers even if the sender labels them audio/pcm.
		head := data[:min(len(data), 512)]
		looksTextual := utf8.Valid(head) && !bytes.ContainsRune(head, 0)
		return len(data)%2 == 0 && !looksTextual &&
			!bytes.HasPrefix(head, []byte("RIFF")) && !bytes.HasPrefix(head, []byte("OggS")) &&
			!bytes.HasPrefix(head, []byte("ID3")) && !bytes.HasPrefix(head, []byte("fLaC"))
	}
	return false
}

func validWAV(data []byte) bool {
	if len(data) < 44 || string(data[:4]) != "RIFF" || string(data[8:12]) != "WAVE" ||
		uint64(binary.LittleEndian.Uint32(data[4:8]))+8 != uint64(len(data)) {
		return false
	}
	var block uint16
	for chunks := data[12:]; len(chunks) >= 8; {
		length := int(binary.LittleEndian.Uint32(chunks[4:8]))
		name := string(chunks[:4])
		chunks = chunks[8:]
		if length < 0 || length > len(chunks) {
			return false
		}
		switch name {
		case "fmt ":
			if length < 16 || binary.LittleEndian.Uint16(chunks[2:4]) == 0 || binary.LittleEndian.Uint32(chunks[4:8]) == 0 {
				return false
			}
			block = binary.LittleEndian.Uint16(chunks[12:14])
		case "data":
			return block > 0 && length > 0 && length%int(block) == 0
		}
		length += length % 2
		if length > len(chunks) {
			return false
		}
		chunks = chunks[length:]
	}
	return false
}
