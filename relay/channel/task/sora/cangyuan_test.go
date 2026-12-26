package sora

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCangyuanVideoContract(t *testing.T) {
	const base = `{"model":"public","prompt":"light","duration":5`
	for _, suffix := range []string{
		`,"seconds":4`, `,"duration":15`, `,"Duration":15`, `,"resolution":"1080p"`,
		`,"size":"720x1280"`, `,"n":2`, `,"first_image_url":"https://8.8.8.8/a"`,
		`,"source":"custom"`, `,"reference_image_urls":["http://8.8.8.8/x"]`,
		`,"reference_audios":["https://127.0.0.1/x"]`, `,"reference_videos":["https://[::1]/"]`,
		`,"reference_videos":["https://8.8.8.8/a","https://8.8.8.8/a","https://8.8.8.8/a","https://8.8.8.8/a"]`,
		`,"reference_image_urls":[` + strings.Repeat(`"https://8.8.8.8/x",`, 9) + `"https://8.8.8.8/x"]`,
	} {
		_, err := CangyuanBody(context.Background(), []byte(base+suffix+"}"), "public", CangyuanLegacy)
		require.Error(t, err, suffix)
	}
	for _, value := range []string{"3", "16", "4.5", "null", "true", `"5"`} {
		_, err := CangyuanBody(context.Background(), []byte(strings.TrimSuffix(base, "5")+value+"}"), "public", CangyuanLegacy)
		require.Error(t, err)
	}
	_, err := CangyuanBody(context.Background(), []byte(`{"model":"public","prompt":"light"}`), "public", CangyuanLegacy)
	require.Error(t, err)
	_, err = CangyuanBody(context.Background(), []byte(base+"}"), "public", "other@ID22")
	require.Error(t, err)
	_, err = CangyuanBody(context.Background(), []byte(`{"model":"x@ID2","prompt":"light","duration":4}`), "x@ID2", CangyuanPinned)
	require.Error(t, err)
	body, err := CangyuanBody(context.Background(), []byte(`{"model":"public","prompt":"light","seconds":"4"}`), "public", CangyuanPinned)
	require.NoError(t, err)
	require.JSONEq(t, `{"model":"dreamina-seedance-2.0-fast@ID70376","prompt":"light","duration":4}`, string(body))
}
