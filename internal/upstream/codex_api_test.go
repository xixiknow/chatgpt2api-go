package upstream_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/basketikun/chatgpt2api/internal/config"
	"github.com/basketikun/chatgpt2api/internal/service"
	"github.com/basketikun/chatgpt2api/internal/upstream"
)

func TestCodexAPIDirectImagesGenerationAndEdit(t *testing.T) {
	wantPNG := []byte("fake-png-bytes")
	wantB64 := base64.StdEncoding.EncodeToString(wantPNG)

	var gotPath, gotModel, gotFormat, gotBackground, gotBeta string
	var gotImagesCount int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotBeta = r.Header.Get("OpenAI-Beta")
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		gotModel, _ = req["model"].(string)
		gotFormat, _ = req["output_format"].(string)
		gotBackground, _ = req["background"].(string)
		if imgs, ok := req["images"].([]any); ok {
			gotImagesCount = len(imgs)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []map[string]any{{"b64_json": wantB64}},
		})
	}))
	defer srv.Close()

	client := upstream.NewCodexAPI("tok-test", srv.URL+"/backend-api/codex/responses", "", service.NewProxyService(&config.Config{})).WithAccountID("acct-1")

	img, err := client.StartImageGen(
		context.Background(), "a sunset", "gpt-6-luna", "gpt-image-2.6-sunburst", nil, "1024x1024", "auto",
		upstream.CodexImageOptions{OutputFormat: "webp", Background: "transparent"},
	)
	if err != nil {
		if strings.Contains(err.Error(), "access permissions") || strings.Contains(err.Error(), "connectex") {
			t.Skipf("sandbox blocks loopback HTTP: %v", err)
		}
		t.Fatalf("StartImageGen direct failed: %v", err)
	}
	if string(img) != string(wantPNG) || gotPath != "/backend-api/codex/images/generations" || gotModel != "gpt-image-2.6-sunburst" || gotFormat != "webp" || gotBackground != "transparent" || gotBeta != "" {
		t.Fatalf("unexpected direct generation: path=%q model=%q format=%q bg=%q beta=%q", gotPath, gotModel, gotFormat, gotBackground, gotBeta)
	}

	// Edit route sends images[] to /backend-api/codex/images/edits
	img2, err := client.StartImageGen(
		context.Background(), "edit sunset", "gpt-6-luna", "gpt-image-2.5-flare", []string{"AA=="}, "1024x1024", "high",
	)
	if err != nil {
		t.Fatalf("StartImageGen edit failed: %v", err)
	}
	if string(img2) != string(wantPNG) || gotPath != "/backend-api/codex/images/edits" || gotModel != "gpt-image-2.5-flare" || gotImagesCount != 1 {
		t.Fatalf("unexpected direct edit: path=%q model=%q images=%d", gotPath, gotModel, gotImagesCount)
	}
}

func TestCodexAPIImageIntegration(t *testing.T) {
	token := os.Getenv("TEST_CHATGPT_ACCESS_TOKEN")
	if token == "" {
		t.Skip("set TEST_CHATGPT_ACCESS_TOKEN to run upstream integration tests")
	}
	cfg := &config.Config{}
	client := upstream.NewCodexAPI(token, upstream.CodexBaseURL, "", service.NewProxyService(cfg))
	image, err := client.StartImageGen(context.Background(), "A highly detailed square 2K image of a quiet futuristic library at sunrise", "gpt-6-luna", "gpt-image-2.6-sunburst", nil, "1024x1024", "auto")
	if err != nil {
		t.Fatal(err)
	}
	if len(image) == 0 {
		t.Fatal("missing image")
	}
}
