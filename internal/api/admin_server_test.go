package api

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/mhersson/contextmatrix/internal/auth"
	"github.com/mhersson/contextmatrix/internal/authstore"
)

// newAdminTestServer serves the router built from cfg. In none mode cfg is
// used as given; multi mode adds an auth service seeded with an admin
// ("root") and a non-admin ("bob").
func newAdminTestServer(t *testing.T, cfg RouterConfig, multiMode bool) *httptest.Server {
	t.Helper()

	if multiMode {
		st, err := authstore.Open(filepath.Join(t.TempDir(), "auth.db"))
		require.NoError(t, err)
		t.Cleanup(func() { _ = st.Close() })

		svc := auth.NewService(st, time.Hour)

		seed := func(username, password string, isAdmin bool) {
			u, err := st.CreateUser(t.Context(), username, username, isAdmin, time.Now())
			require.NoError(t, err)

			hash, err := auth.HashPassword(password)
			require.NoError(t, err)
			require.NoError(t, st.SetPasswordHash(t.Context(), u.ID, hash, time.Now()))
		}

		seed("root", "root password1", true)
		seed("bob", "bob password1", false)

		cfg.AuthService = svc
		cfg.AuthMode = "multi"
	}

	server := httptest.NewServer(newTestRouter(cfg))
	t.Cleanup(server.Close)

	return server
}

// adminRequest builds a request carrying the CSRF header the router
// requires on every non-safe method, a JSON body when given, and an
// optional session cookie.
func adminRequest(t *testing.T, method, url string, body any, cookie *http.Cookie) *http.Request {
	t.Helper()

	var (
		req *http.Request
		err error
	)

	if body == nil {
		req, err = http.NewRequest(method, url, nil)
	} else {
		req, err = http.NewRequest(method, url, jsonBody(t, body))
	}

	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Requested-With", "contextmatrix")

	if cookie != nil {
		req.AddCookie(cookie)
	}

	return req
}
