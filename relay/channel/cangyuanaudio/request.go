// Package cangyuanaudio translates Muse audio orders at the provider boundary.
// The caller owns admission, persistence, polling cadence and settlement.
package cangyuanaudio

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
)

const (
	speechPath        = "/v1/audio/speech"
	transcriptionPath = "/v1/audio/transcriptions"
	maxAudio          = 32 << 20
	maxFields         = 1 << 20
	maxReceipt        = 4 << 20
)

var ErrRequest = errors.New("invalid Muse audio request")

// Delivery survives the submission so recovery can validate the corresponding result.
type Delivery struct {
	Type   string `json:"type"`
	Format string `json:"format"`
	Async  bool   `json:"async"`
}

type Order struct {
	Delivery
	BodyHash    string
	path        string
	contentType string
	body        []byte
}

func readBounded(r io.Reader, limit int64) ([]byte, bool) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	return data, err == nil && int64(len(data)) <= limit
}

// Parse consumes a fresh request body. Both model arguments come from routing.
// The original headers and multipart metadata never enter the provider request.
func Parse(req *http.Request, publicModel, mappedModel string) (*Order, error) {
	if req == nil || req.URL == nil || req.Method != http.MethodPost || req.Body == nil || strings.TrimSpace(publicModel) == "" {
		return nil, ErrRequest
	}
	contentType, params, err := mime.ParseMediaType(req.Header.Get("Content-Type"))
	if err != nil {
		return nil, ErrRequest
	}
	switch req.URL.Path {
	case speechPath:
		if mappedModel == "muse-tts" && contentType == "application/json" {
			return parseSpeech(req.Body, publicModel, mappedModel)
		}
	case transcriptionPath:
		if mappedModel == "muse-asr" && contentType == "multipart/form-data" && params["boundary"] != "" {
			return parseTranscription(req.Body, params["boundary"], publicModel, mappedModel)
		}
	}
	return nil, ErrRequest
}

func parseSpeech(body io.Reader, publicModel, mappedModel string) (*Order, error) {
	raw, ok := readBounded(body, maxFields)
	var fields map[string]json.RawMessage
	if !ok || !utf8.Valid(raw) || common.Unmarshal(raw, &fields) != nil {
		return nil, ErrRequest
	}
	delivery := Delivery{Type: "speech", Format: "mp3"}
	values := make(map[string]any)
	for key, data := range fields {
		if string(data) == "null" {
			return nil, ErrRequest
		}
		switch key {
		case "model", "input", "voice", "response_format":
			var value string
			if common.Unmarshal(data, &value) != nil || strings.TrimSpace(value) == "" {
				return nil, ErrRequest
			}
			values[key] = value
			if key == "response_format" {
				delivery.Format = value
			}
		case "async":
			if common.Unmarshal(data, &delivery.Async) != nil {
				return nil, ErrRequest
			}
		default:
			return nil, ErrRequest
		}
	}
	if values["model"] != publicModel || values["input"] == nil || speechMIME[delivery.Format] == "" {
		return nil, ErrRequest
	}
	values["model"], values["async"] = mappedModel, true
	payload, err := common.Marshal(values)
	if err != nil {
		return nil, ErrRequest
	}
	return &Order{Delivery: delivery, BodyHash: fmt.Sprintf("%x", sha256.Sum256(raw)), path: speechPath, contentType: "application/json", body: payload}, nil
}

func parseTranscription(body io.Reader, boundary, publicModel, mappedModel string) (*Order, error) {
	reader := multipart.NewReader(io.LimitReader(body, maxAudio+maxFields), boundary)
	fields := make(map[string]string)
	var file []byte
	var extension string
	for {
		part, err := reader.NextRawPart()
		if err == io.EOF {
			break
		}
		if err != nil || part.Header.Get("Content-Transfer-Encoding") != "" {
			return nil, ErrRequest
		}
		key := part.FormName()
		if key == "file" {
			if file != nil || part.FileName() == "" {
				return nil, ErrRequest
			}
			extension = strings.TrimPrefix(strings.ToLower(filepath.Ext(part.FileName())), ".")
			var ok bool
			file, ok = readBounded(part, maxAudio)
			if !ok || uploadMIME[extension] == "" || !audioMatches(file, extension) {
				return nil, ErrRequest
			}
			continue
		}
		if _, exists := fields[key]; exists || part.FileName() != "" {
			return nil, ErrRequest
		}
		raw, ok := readBounded(part, maxFields)
		if !ok || !utf8.Valid(raw) {
			return nil, ErrRequest
		}
		value := string(raw)
		switch key {
		case "model", "language", "prompt":
		case "temperature":
			temp, err := strconv.ParseFloat(value, 64)
			if err != nil || math.IsNaN(temp) || temp < 0 || temp > 1 {
				return nil, ErrRequest
			}
		case "async":
			if value != "true" && value != "false" {
				return nil, ErrRequest
			}
		case "response_format":
			if value != "json" && value != "text" && value != "verbose_json" {
				return nil, ErrRequest
			}
		default:
			return nil, ErrRequest
		}
		fields[key] = value
	}
	if fields["model"] != publicModel || len(file) == 0 {
		return nil, ErrRequest
	}
	delivery := Delivery{Type: "transcription", Format: fields["response_format"], Async: fields["async"] == "true"}
	if delivery.Format == "" {
		delivery.Format = "json"
	}
	// Bind the original model, delivery options, format and file bytes, independently
	// of random multipart boundaries, field ordering or the generated filename.
	canonical, err := common.Marshal(fields)
	if err != nil {
		return nil, ErrRequest
	}
	digest := sha256.New()
	digest.Write(canonical)
	fmt.Fprintf(digest, "\x00%s\x00", extension)
	digest.Write(file)
	fields["model"], fields["async"] = mappedModel, "true"
	var payload bytes.Buffer
	writer := multipart.NewWriter(&payload)
	for key, value := range fields {
		if writer.WriteField(key, value) != nil {
			return nil, ErrRequest
		}
	}
	header := make(textproto.MIMEHeader)
	header.Set("Content-Disposition", `form-data; name="file"; filename="audio.`+extension+`"`)
	header.Set("Content-Type", uploadMIME[extension])
	part, err := writer.CreatePart(header)
	if err != nil {
		return nil, ErrRequest
	}
	if _, err = part.Write(file); err != nil || writer.Close() != nil {
		return nil, ErrRequest
	}
	return &Order{Delivery: delivery, BodyHash: fmt.Sprintf("%x", digest.Sum(nil)), path: transcriptionPath, contentType: writer.FormDataContentType(), body: payload.Bytes()}, nil
}
