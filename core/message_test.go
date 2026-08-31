package core

import (
	"testing"

	tele "gopkg.in/telebot.v3"
)

func TestInsertCloneChoiceUsesAdminCallback(t *testing.T) {
	previousAdminUID := msbconf.AdminUid
	msbconf.AdminUid = 12345
	defer func() { msbconf.AdminUid = previousAdminUID }()

	selector := &tele.ReplyMarkup{}
	selector.Inline(
		selector.Row(selector.Data("first", "first")),
		selector.Row(selector.Data("last", "last")),
	)

	insertCloneChoice(selector, &tele.User{ID: msbconf.AdminUid})

	if len(selector.InlineKeyboard) != 3 {
		t.Fatalf("row count = %d, want 3", len(selector.InlineKeyboard))
	}
	if got := selector.InlineKeyboard[1][0]; got.Unique != CB_CLONE_SET || got.Data != "" || got.URL != "" {
		t.Fatalf("admin clone button = %+v, want callback %q", got, CB_CLONE_SET)
	}
	if got := selector.InlineKeyboard[1][0].Text; got != "Clone sticker set/克隆贴纸包" {
		t.Fatalf("admin clone label = %q", got)
	}
	if got := selector.InlineKeyboard[2][0].Unique; got != "last" {
		t.Fatalf("existing rows were not preserved: got %q", got)
	}
}

func TestInsertCloneChoiceUsesPremiumBotLinkForNonAdmin(t *testing.T) {
	previousAdminUID := msbconf.AdminUid
	msbconf.AdminUid = 12345
	defer func() { msbconf.AdminUid = previousAdminUID }()

	selector := &tele.ReplyMarkup{}
	selector.Inline(selector.Row(selector.Data("first", "first")))

	insertCloneChoice(selector, &tele.User{ID: 67890})

	if len(selector.InlineKeyboard) != 2 {
		t.Fatalf("row count = %d, want 2", len(selector.InlineKeyboard))
	}
	got := selector.InlineKeyboard[1][0]
	if got.URL != cloneBotURL || got.Data != "" {
		t.Fatalf("non-admin clone button = %+v, want URL %q", got, cloneBotURL)
	}
	if got.Text != "Clone set (Premium)/克隆贴纸包（Premium）" {
		t.Fatalf("non-admin clone label = %q", got.Text)
	}
}
