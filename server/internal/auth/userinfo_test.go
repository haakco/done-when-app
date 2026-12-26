package auth

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

// Bodies follow Custd's userinfo: the application identity claims, where email and email_verified are
// both absent unless the email scope was granted and the directory answered.
func TestUserinfoVerifiedEmail(t *testing.T) {
	t.Parallel()
	const claims = `"sub":"user-1","aud":["app"],"principal_kind":"application","token_purpose":"application_identity"`
	cases := []struct {
		name   string
		status int
		body   string
		want   string
		err    error
	}{
		{name: "verified", status: 200, body: `{` + claims + `,"email":"alice@example.com","email_verified":true}`, want: "alice@example.com"},
		{name: "unverified", status: 200, body: `{` + claims + `,"email":"alice@example.com","email_verified":false}`},
		{name: "email scope not granted", status: 200, body: `{` + claims + `}`},
		{name: "another account", status: 200, body: `{"sub":"user-2","email":"bob@example.com","email_verified":true}`, err: ErrTokenRefused},
		{name: "token refused", status: 401, body: `{"error":"request_unauthorized"}`, err: ErrTokenRefused},
		{name: "server error", status: 502, body: `bad gateway`, err: ErrUserinfoUnavailable},
		{name: "not json", status: 200, body: `<html>`, err: ErrUserinfoUnavailable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/userinfo" || r.Header.Get("Authorization") != "Bearer access-token" {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			got, err := NewUserinfoClient(srv.URL+"/", srv.Client()).VerifiedEmail(t.Context(), "access-token", accountOwnerID(srv.URL, "user-1"))
			if got != tc.want || !errors.Is(err, tc.err) {
				t.Fatalf("VerifiedEmail() = %q, %v; want %q, %v", got, err, tc.want, tc.err)
			}
		})
	}

	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	if _, err := NewUserinfoClient(gone.URL, nil).VerifiedEmail(t.Context(), "access-token", "x"); !errors.Is(err, ErrUserinfoUnavailable) {
		t.Fatalf("unreachable issuer err = %v, want ErrUserinfoUnavailable", err)
	}
}
