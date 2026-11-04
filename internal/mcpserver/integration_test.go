package mcpserver

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/greenlogles/fileyard/internal/auth"
	"github.com/greenlogles/fileyard/internal/content"
	"github.com/greenlogles/fileyard/internal/dbtest"
	"github.com/greenlogles/fileyard/internal/files"
	"github.com/greenlogles/fileyard/internal/index"
	"github.com/greenlogles/fileyard/internal/mcpauth"
	"github.com/greenlogles/fileyard/internal/space"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type inProcessTransport struct {
	token   string
	handler http.Handler
}

func (t inProcessTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.Header = req.Header.Clone()
	clone.Header.Set("Authorization", "Bearer "+t.token)
	recorder := httptest.NewRecorder()
	t.handler.ServeHTTP(recorder, clone)
	return recorder.Result(), nil
}

func TestStreamableHTTPAdvertisesToolsByOAuthScope(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	database := dbtest.Open(t)
	authSvc := auth.NewService(database)
	user, err := authSvc.CreateUser(ctx, "mcp@example.com", "password123", "MCP", false)
	if err != nil {
		t.Fatal(err)
	}
	spaces := space.NewService(database, filepath.Join(t.TempDir(), "spaces"))
	sp, err := spaces.Create(ctx, "Documents", user.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	idx := index.NewScanner(database, spaces, log)
	fileSvc := files.NewService(spaces, idx, 0)
	trash := files.NewTrashService(fileSvc, database, time.Hour)
	contentSvc := content.New(database, fileSvc, idx, content.Config{Workers: 1, MaxFileBytes: 1 << 20, MaxTextBytes: 1 << 20}, log)
	oauth := mcpauth.New(database, authSvc, spaces, "https://files.example.test")
	client, err := oauth.RegisterClient(ctx, mcpauth.Registration{
		ClientName: "SDK test", RedirectURIs: []string{"https://client.example.test/callback"},
	})
	if err != nil {
		t.Fatal(err)
	}
	verifier := strings.Repeat("v", 43)
	sum := sha256.Sum256([]byte(verifier))
	issue := func(scope, access string) string {
		t.Helper()
		req := mcpauth.AuthorizationRequest{
			ClientID: client.ID, RedirectURI: client.RedirectURIs[0], Scope: scope,
			Challenge: base64.RawURLEncoding.EncodeToString(sum[:]), Resource: oauth.Resource(),
		}
		code, err := oauth.IssueCode(ctx, user.ID, req, []mcpauth.GrantChoice{{SpaceID: sp.ID, Access: access}})
		if err != nil {
			t.Fatal(err)
		}
		pair, err := oauth.ExchangeCode(ctx, client.ID, code, client.RedirectURIs[0], verifier, oauth.Resource())
		if err != nil {
			t.Fatal(err)
		}
		return pair.AccessToken
	}

	handler := New(oauth, fileSvc, trash, idx, contentSvc, "https://files.example.test", 1<<20, "test", log)

	toolsFor := func(token string) map[string]*mcp.Tool {
		t.Helper()
		client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1"}, nil)
		session, err := client.Connect(ctx, &mcp.StreamableClientTransport{
			Endpoint:             "http://files.example.test/mcp",
			HTTPClient:           &http.Client{Transport: inProcessTransport{token: token, handler: handler}},
			DisableStandaloneSSE: true,
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer session.Close()
		listed, err := session.ListTools(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]*mcp.Tool{}
		for _, tool := range listed.Tools {
			out[tool.Name] = tool
		}
		called, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "list_spaces"})
		if err != nil {
			t.Fatal(err)
		}
		if called.IsError {
			t.Fatalf("list_spaces returned a tool error: %v", called.Content)
		}
		return out
	}

	readTools := toolsFor(issue(mcpauth.ScopeRead, "read"))
	if readTools["search"] == nil || readTools["fetch"] == nil || readTools["read_file_text"] == nil {
		t.Fatalf("read connection is missing required tools: %v", readTools)
	}
	if readTools["create_text_file"] != nil || readTools["move_file"] != nil || readTools["trash_file"] != nil {
		t.Fatalf("read-only connection was offered write tools: %v", readTools)
	}
	if readTools["search"].Meta["securitySchemes"] == nil {
		t.Fatal("search does not advertise its OAuth security scheme")
	}
	if profile := readTools["get_profile"]; profile == nil || profile.Meta["openai/profile"] != true {
		t.Fatalf("get_profile is missing the OpenAI profile marker: %+v", profile)
	}
	readGrantWithWriteScope := toolsFor(issue(mcpauth.ScopeWrite, "read"))
	if readGrantWithWriteScope["create_text_file"] != nil || readGrantWithWriteScope["move_file"] != nil {
		t.Fatalf("read-only space grants were widened by the requested OAuth scope: %v", readGrantWithWriteScope)
	}

	writeTools := toolsFor(issue(mcpauth.ScopeWrite, "write"))
	if writeTools["create_text_file"] == nil || writeTools["move_file"] == nil || writeTools["trash_file"] == nil {
		t.Fatalf("write connection is missing safe write tools: %v", writeTools)
	}
}
