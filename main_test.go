package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"
)

const testBoardID = "board-1"

func setupTestDB(t *testing.T) {
	t.Chdir(t.TempDir())
	err := os.Mkdir("data", 0o755)
	if err != nil {
		t.Fatal(err)
	}
	db = initializeDB()
	t.Cleanup(func() {
		db.Close()
	})
}

func setupPlanka(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/access-tokens" {
			w.Write([]byte(`{"item":"test-token"}`))
			return
		}
		handler(w, r)
	}))
	t.Cleanup(server.Close)
	t.Setenv("PLANKA_URL", server.URL)
	authToken = ""
	authExpires = 0
	boardLists = BoardLists{
		testBoardID: {
			{Name: "Backlog", ID: "list-backlog"},
			{Name: "Completed", ID: "list-completed"},
		},
	}
	return server
}

func insertTask(t *testing.T, cardID string, listID string) {
	_, err := db.Exec("INSERT INTO tasks (thread_id, planka_card_id, planka_list_id, planka_board_id) VALUES (?, ?, ?, ?)",
		"thread-"+cardID, cardID, listID, testBoardID)
	if err != nil {
		t.Fatal(err)
	}
}

// A query that waits for the single SQLite connection fails here instead of hanging the test.
func assertDatabaseUsable(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var taskCount int
	err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM tasks").Scan(&taskCount)
	if err != nil {
		t.Fatalf("database not usable after the poll: %v", err)
	}
}

func writeBadGateway(w http.ResponseWriter) {
	w.WriteHeader(http.StatusBadGateway)
	w.Write([]byte("<html><body>502 Bad Gateway</body></html>"))
}

func TestCheckCardListReturnsErrorOnPlankaBadGateway(t *testing.T) {
	setupTestDB(t)
	setupPlanka(t, func(w http.ResponseWriter, r *http.Request) {
		writeBadGateway(w)
	})
	insertTask(t, "card-1", "list-backlog")

	err := checkCardList(testBoardID, "list-backlog", "Backlog", nil)
	if err == nil {
		t.Fatal("expected an error for a 502 HTML page")
	}
	assertDatabaseUsable(t)
}

func TestCheckCardListReturnsErrorWhenPlankaIsDown(t *testing.T) {
	setupTestDB(t)
	server := setupPlanka(t, func(w http.ResponseWriter, r *http.Request) {})
	server.Close()
	insertTask(t, "card-1", "list-backlog")

	err := checkCardList(testBoardID, "list-backlog", "Backlog", nil)
	if err == nil {
		t.Fatal("expected an error for a refused connection")
	}
	assertDatabaseUsable(t)
}

func TestCheckCardListSkipsCardThatFailsToLoad(t *testing.T) {
	setupTestDB(t)
	var cardRequests atomic.Int32
	setupPlanka(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/lists/") {
			w.Write([]byte(`{"items":[]}`))
			return
		}
		cardRequests.Add(1)
		if r.URL.Path == "/api/cards/card-broken" {
			writeBadGateway(w)
			return
		}
		w.Write([]byte(`{"item":{"id":"card-ok","listId":"list-not-on-board"}}`))
	})
	insertTask(t, "card-broken", "list-backlog")
	insertTask(t, "card-ok", "list-backlog")

	err := checkCardList(testBoardID, "list-backlog", "Backlog", nil)
	if err != nil {
		t.Fatalf("expected the failing card to be skipped, got %v", err)
	}
	if cardRequests.Load() != 2 {
		t.Fatalf("expected both cards to be checked, got %d requests", cardRequests.Load())
	}
	assertDatabaseUsable(t)
}

func TestCreateCommentReturnsErrorOnPlankaBadGateway(t *testing.T) {
	setupTestDB(t)
	setupPlanka(t, func(w http.ResponseWriter, r *http.Request) {
		writeBadGateway(w)
	})
	insertTask(t, "card-1", "list-backlog")
	message := &discordgo.Message{ID: "1100000000000000000", Content: "A reply"}

	err := createComment(testBoardID, "Tester", "thread-card-1", message, message.Content, message.ID, nil)
	if err == nil {
		t.Fatal("expected an error for a 502 HTML page")
	}
	assertDatabaseUsable(t)
}

func TestDeleteSyncedCommentReturnsErrorWhenPlankaIsDown(t *testing.T) {
	setupTestDB(t)
	server := setupPlanka(t, func(w http.ResponseWriter, r *http.Request) {})
	server.Close()
	_, err := db.Exec("INSERT INTO comments (message_id, comment_id, planka_card_id) VALUES (?, ?, ?)", "message-1", "comment-1", "card-1")
	if err != nil {
		t.Fatal(err)
	}

	err = deleteSyncedComment("message-1")
	if err == nil {
		t.Fatal("expected an error for a refused connection")
	}
	assertDatabaseUsable(t)
}

func TestGetAuthTokenReturnsErrorOnPlankaBadGateway(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeBadGateway(w)
	}))
	defer server.Close()
	t.Setenv("PLANKA_URL", server.URL)
	authToken = ""
	authExpires = 0

	_, err := getAuthToken()
	if err == nil {
		t.Fatal("expected an error for a 502 HTML page")
	}
	if authToken != "" {
		t.Fatalf("expected no cached token, got %q", authToken)
	}
}
