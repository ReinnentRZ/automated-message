package whatsapp

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"aeris-bot/internal/config"
	"aeris-bot/internal/database"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

func TestHandleEventFiltersHistorySyncAndNoteToSelfLID(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "router_test.db")
	db, err := database.Open(dbPath)
	if err != nil {
		t.Fatalf("database.Open failed: %v", err)
	}
	defer db.Close()

	repo := database.NewRepository(db)
	ownPN := types.NewJID("6281111111111", types.DefaultUserServer)
	ownLID := types.NewJID("99887766554433", types.HiddenUserServer)

	rawClient := &whatsmeow.Client{
		Store: &store.Device{
			ID:  &ownPN,
			LID: ownLID,
		},
	}
	waClient := &Client{
		raw:  rawClient,
		repo: repo,
		cfg:  &config.Config{AutoPauseDuration: 60 * time.Minute},
	}
	router := NewRouter(ctx, waClient, repo, nil, &config.Config{
		AutoPauseDuration:  60 * time.Minute,
		DMDebounceDuration: 4 * time.Second,
	})
	defer router.Stop()

	// 1. Old History Sync IsFromMe message (>30s before startTime) must NOT auto-pause.
	oldChat := types.NewJID("6282222222222", types.DefaultUserServer)
	router.HandleEvent(&events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{
				Chat:     oldChat,
				Sender:   ownPN,
				IsFromMe: true,
			},
			ID:        "HIST-001",
			Timestamp: time.Now().Add(-2 * time.Minute),
		},
		Message: &waE2E.Message{Conversation: proto.String("old manual reply")},
	})

	// 2. Recent Note to Self (@lid) non-command message must NOT auto-pause.
	router.HandleEvent(&events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{
				Chat:     ownLID,
				Sender:   ownLID,
				IsFromMe: true,
			},
			ID:        "SELF-LID-001",
			Timestamp: time.Now(),
		},
		Message: &waE2E.Message{Conversation: proto.String("catatan toko")},
	})

	// Give any async goroutines a moment to settle if erroneously spawned.
	time.Sleep(80 * time.Millisecond)

	if paused, _, err := repo.IsChatPaused(ctx, oldChat.String()); err != nil || paused {
		t.Fatalf("expected old history sync chat not to be paused, got paused=%v err=%v", paused, err)
	}
	if paused, _, err := repo.IsChatPaused(ctx, ownLID.String()); err != nil || paused {
		t.Fatalf("expected Note to Self (@lid) not to be paused, got paused=%v err=%v", paused, err)
	}

	// 3. Verify isSelfChat recognizes both PN and @lid Note to Self, and ignores other chats.
	if !router.isSelfChat(false, ownPN) {
		t.Fatalf("expected own PN JID to be recognized as self-chat")
	}
	if !router.isSelfChat(false, ownLID) {
		t.Fatalf("expected own LID JID to be recognized as self-chat")
	}
	if router.isSelfChat(false, oldChat) {
		t.Fatalf("expected external customer JID not to be recognized as self-chat")
	}
}
