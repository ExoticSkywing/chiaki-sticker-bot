package core

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	tele "gopkg.in/telebot.v3"
)

func TestDownloadTelegramFileFromLocalBotAPIPath(t *testing.T) {
	source := filepath.Join(t.TempDir(), "source.zip")
	want := []byte("local bot api file")
	if err := os.WriteFile(source, want, 0o600); err != nil {
		t.Fatal(err)
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/bottest-token/getFile" {
			t.Fatalf("unexpected request path: %s", r.URL.Path)
		}
		fmt.Fprintf(w, `{"ok":true,"result":{"file_id":"file-id","file_unique_id":"unique","file_path":%q}}`, source)
	}))
	defer server.Close()

	bot, err := tele.NewBot(tele.Settings{URL: server.URL, Token: "test-token", Offline: true})
	if err != nil {
		t.Fatal(err)
	}
	oldConf := msbconf
	msbconf.BotAPIURL = server.URL
	t.Cleanup(func() { msbconf = oldConf })

	destination := filepath.Join(t.TempDir(), "download.zip")
	file := &tele.File{FileID: "file-id"}
	if err := downloadTelegramFile(bot, file, destination); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(destination)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Fatalf("downloaded content = %q, want %q", got, want)
	}
	if file.FilePath != source || file.FileLocal != destination {
		t.Fatalf("file paths = remote %q local %q", file.FilePath, file.FileLocal)
	}
}
