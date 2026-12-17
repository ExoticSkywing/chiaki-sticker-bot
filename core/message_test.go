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

func TestBuildTGLinkChoiceMarkupIncludesCloneButton(t *testing.T) {
	previousAdminUID := msbconf.AdminUid
	msbconf.AdminUid = 12345
	defer func() { msbconf.AdminUid = previousAdminUID }()

	adminUnowned := buildTGLinkChoiceMarkup(false, &tele.User{ID: msbconf.AdminUid})
	if len(adminUnowned.InlineKeyboard) != 3 {
		t.Fatalf("admin unowned rows = %d, want 3", len(adminUnowned.InlineKeyboard))
	}
	if adminUnowned.InlineKeyboard[0][0].Unique != CB_DN_WHOLE ||
		adminUnowned.InlineKeyboard[1][0].Unique != CB_CLONE_SET ||
		adminUnowned.InlineKeyboard[2][0].Unique != CB_BYE {
		t.Fatalf("unexpected admin unowned buttons: %+v", adminUnowned.InlineKeyboard)
	}

	userOwned := buildTGLinkChoiceMarkup(true, &tele.User{ID: 67890})
	if len(userOwned.InlineKeyboard) != 3 {
		t.Fatalf("user owned rows = %d, want 3", len(userOwned.InlineKeyboard))
	}
	if userOwned.InlineKeyboard[0][0].Unique != CB_DN_WHOLE ||
		userOwned.InlineKeyboard[1][0].URL != cloneBotURL ||
		userOwned.InlineKeyboard[2][0].Unique != CB_MANAGE {
		t.Fatalf("unexpected user owned buttons: %+v", userOwned.InlineKeyboard)
	}
}

func TestStickerSetURL(t *testing.T) {
	if got := stickerSetURL("my_pack_by_bot", false); got != "https://t.me/addstickers/my_pack_by_bot" {
		t.Fatalf("regular URL = %q", got)
	}
	if got := stickerSetURL("my_emoji_by_bot", true); got != "https://t.me/addemoji/my_emoji_by_bot" {
		t.Fatalf("custom emoji URL = %q", got)
	}
}
