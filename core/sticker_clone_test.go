package core

import (
	"errors"
	"testing"

	tele "gopkg.in/telebot.v3"
)

func TestCloneSourceSetID(t *testing.T) {
	tests := []struct {
		name         string
		message      *tele.Message
		stripCommand bool
		want         string
	}{
		{
			name:         "command with share link",
			message:      &tele.Message{Text: "/clone https://t.me/addstickers/source_pack"},
			stripCommand: true,
			want:         "source_pack",
		},
		{
			name:    "sticker message",
			message: &tele.Message{Sticker: &tele.Sticker{SetName: "sticker_source"}},
			want:    "sticker_source",
		},
		{
			name:    "raw set ID",
			message: &tele.Message{Text: "source_pack_by_bot"},
			want:    "source_pack_by_bot",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := cloneSourceSetID(tt.message, tt.stripCommand)
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Fatalf("cloneSourceSetID() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestCloneSourceSetIDMissingCommandArgument(t *testing.T) {
	_, err := cloneSourceSetID(&tele.Message{Text: "/clone"}, true)
	if !errors.Is(err, errCloneSourceMissing) {
		t.Fatalf("error = %v, want errCloneSourceMissing", err)
	}
}

func TestCloneSourceSetIDRejectsNonTelegramLink(t *testing.T) {
	if _, err := cloneSourceSetID(&tele.Message{Text: "https://example.com/source_pack"}, false); err == nil {
		t.Fatal("expected non-Telegram link to be rejected")
	}
}

func TestCloneStickerFilesPreservesOrderEmojiAndFormat(t *testing.T) {
	ss := &tele.StickerSet{Stickers: []tele.Sticker{
		{File: tele.File{FileID: "static-id"}, Emoji: "😀"},
		{File: tele.File{FileID: "animated-id"}, Animated: true, Emoji: "🎉"},
		{File: tele.File{FileID: "video-id"}, Video: true},
	}}

	got := cloneStickerFiles(ss)
	if len(got) != 3 {
		t.Fatalf("file count = %d, want 3", len(got))
	}
	if got[0].fileID != "static-id" || got[0].format != "static" || got[0].emojis[0] != "😀" {
		t.Fatalf("unexpected static sticker: %+v", got[0])
	}
	if got[1].fileID != "animated-id" || got[1].format != "animated" || got[1].emojis[0] != "🎉" {
		t.Fatalf("unexpected animated sticker: %+v", got[1])
	}
	if got[2].fileID != "video-id" || got[2].format != "video" || got[2].emojis[0] != "⭐" {
		t.Fatalf("unexpected video sticker: %+v", got[2])
	}
}

func TestCloneAdminAuthorized(t *testing.T) {
	const adminUID int64 = 12345
	if !cloneAdminAuthorized(&tele.User{ID: adminUID}, adminUID) {
		t.Fatal("configured administrator should be authorized")
	}
	if cloneAdminAuthorized(&tele.User{ID: 67890}, adminUID) {
		t.Fatal("non-administrator should not be authorized")
	}
	if cloneAdminAuthorized(nil, adminUID) {
		t.Fatal("missing sender should not be authorized")
	}
	if cloneAdminAuthorized(&tele.User{ID: adminUID}, 0) {
		t.Fatal("clone should be disabled when no administrator is configured")
	}
}

func TestCloneSourceSetIDSupportsAddEmojiLink(t *testing.T) {
	got, err := cloneSourceSetID(&tele.Message{Text: "https://t.me/addemoji/tiezhitiezhi0029"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if got != "tiezhitiezhi0029" {
		t.Fatalf("cloneSourceSetID() = %q, want %q", got, "tiezhitiezhi0029")
	}
}

func TestIsBareCustomEmojiMessage(t *testing.T) {
	// "🐱" is a single astral-plane rune encoded as 2 UTF-16 code units.
	single := &tele.Message{
		Text: "🐱",
		Entities: tele.Entities{{
			Type:        tele.EntityCustomEmoji,
			Offset:      0,
			Length:      2,
			CustomEmoji: "6201707744907500397",
		}},
	}
	if !isBareCustomEmojiMessage(single) {
		t.Fatal("expected standalone custom emoji message to match")
	}

	multiple := &tele.Message{
		Text: "🐱 🐱",
		Entities: tele.Entities{
			{Type: tele.EntityCustomEmoji, Offset: 0, Length: 2, CustomEmoji: "1"},
			{Type: tele.EntityCustomEmoji, Offset: 3, Length: 2, CustomEmoji: "2"},
		},
	}
	if !isBareCustomEmojiMessage(multiple) {
		t.Fatal("expected whitespace-separated custom emoji message to match")
	}

	mixed := &tele.Message{
		Text: "hi 🐱",
		Entities: tele.Entities{{
			Type:        tele.EntityCustomEmoji,
			Offset:      3,
			Length:      2,
			CustomEmoji: "1",
		}},
	}
	if isBareCustomEmojiMessage(mixed) {
		t.Fatal("expected text containing extra words not to match as bare custom emoji")
	}

	if isBareCustomEmojiMessage(&tele.Message{Text: "🐱"}) {
		t.Fatal("expected standard unicode emoji without entity not to match")
	}
}

func TestGetSIDFromMessageStripsQuery(t *testing.T) {
	got := getSIDFromMessage(&tele.Message{Text: "https://t.me/addemoji/tiezhitiezhi0029/?foo=bar"})
	if got != "tiezhitiezhi0029" {
		t.Fatalf("getSIDFromMessage() = %q, want tiezhitiezhi0029", got)
	}
}
