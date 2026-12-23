// SPDX-License-Identifier: AGPL-3.0-or-later

package kratos_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/kratos"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/kratos/kratostest"
)

func TestWhoamiReadsTheIdentity(t *testing.T) {
	k := kratostest.New(t)
	c := kratos.NewClient(k.URL+"/", nil)
	id := k.AddIdentity(kratostest.Identity{
		Username: "ada", Name: "Ada L", Email: "Ada@Example.com", Verified: true,
		Metadata: map[string]any{"role": "admin", "legacy_casdoor_id": "legacy-1"},
	})
	cookie := k.SignIn(id)
	s, err := c.Whoami(context.Background(), cookie)
	want := kratos.Identity{ID: id, Email: "Ada@Example.com", Username: "ada", Name: "Ada L", EmailVerified: true, Role: "admin", LegacyCasdoorID: "legacy-1"}
	if err != nil || s.Identity != want || s.ID == "" || s.ExpiresAt.IsZero() {
		t.Fatalf("Whoami = %+v %v, want identity %+v", s, err, want)
	}
	if got := k.LastRequest().Header.Get("Cookie"); got != "ory_kratos_session="+cookie {
		t.Fatalf("forwarded Cookie = %q", got)
	}
}

func TestWhoamiErrors(t *testing.T) {
	const active = `"id":"s","active":true`
	for name, tc := range map[string]struct {
		status int
		body   string
		want   error
	}{
		"unauthorized":        {401, `{"error":{"id":"session_inactive"}}`, kratos.ErrNoSession},
		"second factor":       {403, `{"error":{"id":"session_aal2_required"}}`, kratos.ErrSecondFactorRequired},
		"other forbidden":     {403, `{"error":{"id":"x"}}`, kratos.ErrNoSession},
		"inactive":            {200, `{"id":"s","active":false,"identity":{"id":"i"}}`, kratos.ErrNoSession},
		"active missing":      {200, `{"id":"s","identity":{"id":"i"}}`, kratos.ErrNoSession},
		"identity disabled":   {200, `{` + active + `,"identity":{"id":"i","state":"inactive"}}`, kratos.ErrNoSession},
		"no identity":         {200, `{` + active + `}`, kratos.ErrNoSession},
		"server error":        {500, `oops`, kratos.ErrUnavailable},
		"redirect":            {302, ``, kratos.ErrUnavailable},
		"rate limited":        {429, ``, kratos.ErrUnavailable},
		"not json":            {200, `<html>`, kratos.ErrUnavailable},
		"odd trait types":     {200, `{` + active + `,"identity":{"id":"i","traits":{"email":7,"username":[],"name":{"first":"A","last":"B"}},"metadata_public":"x"}}`, nil},
		"metadata is a list":  {200, `{` + active + `,"identity":{"id":"i","metadata_public":["admin"]}}`, nil},
		"no metadata":         {200, `{` + active + `,"identity":{"id":"i","metadata_public":null}}`, nil},
		"unverified addresss": {200, `{` + active + `,"identity":{"id":"i","traits":{"email":"a@example.com"},"verifiable_addresses":[{"value":"b@example.com","verified":true,"via":"email"}]}}`, nil},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Location", "https://elsewhere.example.net/")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			s, err := kratos.NewClient(srv.URL, nil).Whoami(context.Background(), "c")
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if s.Identity.Role != "" || s.Identity.EmailVerified {
				t.Fatalf("identity = %+v, want no privileges", s.Identity)
			}
		})
	}
	if _, err := kratos.NewClient("http://127.0.0.1:1", nil).Whoami(context.Background(), "c"); !errors.Is(err, kratos.ErrUnavailable) {
		t.Fatalf("unreachable = %v", err)
	}
	for _, cookie := range []string{"", strings.Repeat("x", 9000)} {
		if _, err := kratos.NewClient("http://127.0.0.1:1", nil).Whoami(context.Background(), cookie); !errors.Is(err, kratos.ErrNoSession) {
			t.Fatalf("cookie of %d bytes = %v", len(cookie), err)
		}
	}
}

func TestRegister(t *testing.T) {
	k := kratostest.New(t)
	c := kratos.NewClient(k.URL, nil)
	ctx := context.Background()
	in := kratos.Registration{Email: "ada@example.com", Username: "ada", Name: "Ada", Password: "password-123"}
	id, err := c.Register(ctx, in)
	if err != nil || id == "" {
		t.Fatalf("Register = %q %v", id, err)
	}
	if last := k.LastRequest(); last.Method != http.MethodDelete || last.URL.Path != "/self-service/logout/api" {
		t.Fatalf("last request = %s %s, want the API session revoked", last.Method, last.URL)
	}
	if _, err := c.Register(ctx, in); !errors.Is(err, kratos.ErrIdentityExists) {
		t.Fatalf("duplicate = %v", err)
	}
	bad := kratos.Registration{Email: "nope", Username: "bob", Password: "password-123"}
	if _, err := c.Register(ctx, bad); !errors.Is(err, kratos.ErrEmailInvalid) {
		t.Fatalf("bad email = %v", err)
	}
	bad.Email, bad.Password = "bob@example.com", "breached"
	if _, err := c.Register(ctx, bad); !errors.Is(err, kratos.ErrPasswordRejected) {
		t.Fatalf("bad password = %v", err)
	}
	k.SetDown(true)
	if _, err := c.Register(ctx, in); !errors.Is(err, kratos.ErrUnavailable) {
		t.Fatalf("down = %v", err)
	}
	k.SetDown(false)
	k.DisableRegistration()
	if _, err := c.Register(ctx, in); !errors.Is(err, kratos.ErrRegistrationDisabled) {
		t.Fatalf("disabled = %v", err)
	}
}

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func TestValidatorCachesActiveSessionsBriefly(t *testing.T) {
	k := kratostest.New(t)
	ck := &clock{t: time.Now()}
	v := kratos.NewValidator(kratos.NewClient(k.URL, nil), 20*time.Second, ck.now)
	ctx := context.Background()
	cookie := k.SignIn(k.AddIdentity(kratostest.Identity{Username: "ada"}))
	for range 5 {
		if _, err := v.Session(ctx, cookie); err != nil {
			t.Fatal(err)
		}
	}
	if n := k.WhoamiCalls(); n != 1 {
		t.Fatalf("whoami calls = %d, want 1", n)
	}
	// A revocation elsewhere is noticed when the entry expires.
	k.Revoke(cookie)
	ck.advance(19 * time.Second)
	if _, err := v.Session(ctx, cookie); err != nil {
		t.Fatalf("within the TTL = %v", err)
	}
	ck.advance(time.Second)
	if _, err := v.Session(ctx, cookie); !errors.Is(err, kratos.ErrNoSession) {
		t.Fatalf("after the TTL = %v", err)
	}
	// Failures are never cached.
	k.UpdateSession(cookie, func(s *kratostest.Session) { s.Active = true })
	if _, err := v.Session(ctx, cookie); err != nil {
		t.Fatalf("active again = %v", err)
	}
}

func TestValidatorNeverOutlivesTheSession(t *testing.T) {
	k := kratostest.New(t)
	ck := &clock{t: time.Now()}
	v := kratos.NewValidator(kratos.NewClient(k.URL, nil), 20*time.Second, ck.now)
	cookie := k.SignIn(k.AddIdentity(kratostest.Identity{Username: "ada"}))
	k.UpdateSession(cookie, func(s *kratostest.Session) { s.ExpiresAt = ck.now().Add(5 * time.Second) })
	if _, err := v.Session(context.Background(), cookie); err != nil {
		t.Fatal(err)
	}
	ck.advance(6 * time.Second)
	if _, err := v.Session(context.Background(), cookie); !errors.Is(err, kratos.ErrNoSession) {
		t.Fatalf("expired session = %v", err)
	}
}

func TestValidatorSharesOneWhoami(t *testing.T) {
	k := kratostest.New(t)
	v := kratos.NewValidator(kratos.NewClient(k.URL, nil), 0, nil)
	cookie := k.SignIn(k.AddIdentity(kratostest.Identity{Username: "ada"}))
	release := k.HoldWhoami()
	// The request that starts the call gives up; the others must not notice.
	first, cancel := context.WithCancel(context.Background())
	errs := make(chan error, 11)
	go func() { _, err := v.Session(first, cookie); errs <- err }()
	for k.WhoamiCalls() == 0 {
		time.Sleep(time.Millisecond)
	}
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			if _, err := v.Session(context.Background(), cookie); err != nil {
				t.Errorf("waiting request = %v", err)
			}
		})
	}
	cancel()
	if err := <-errs; !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled request = %v", err)
	}
	time.Sleep(20 * time.Millisecond) // let the waiters join
	release()
	wg.Wait()
	if n := k.WhoamiCalls(); n != 1 {
		t.Fatalf("whoami calls = %d, want 1", n)
	}
}

func TestInvalidateBeatsAnAnswerInFlight(t *testing.T) {
	k := kratostest.New(t)
	v := kratos.NewValidator(kratos.NewClient(k.URL, nil), 0, nil)
	ctx := context.Background()
	cookie := k.SignIn(k.AddIdentity(kratostest.Identity{Username: "ada"}))
	s, err := v.Session(ctx, cookie)
	if err != nil {
		t.Fatal(err)
	}
	v.Invalidate(s.ID)
	// Kratos has not processed the logout yet and still answers "active".
	release := k.HoldWhoami()
	done := make(chan error, 1)
	go func() { _, err := v.Session(ctx, cookie); done <- err }()
	for k.WhoamiCalls() < 2 {
		time.Sleep(time.Millisecond)
	}
	k.Revoke(cookie)
	release()
	if err := <-done; !errors.Is(err, kratos.ErrNoSession) {
		t.Fatalf("late answer = %v, want ErrNoSession", err)
	}
	v.Invalidate("") // no-op
}

type panicTransport struct{}

func (panicTransport) RoundTrip(*http.Request) (*http.Response, error) { panic("transport bug") }

// The shared whoami runs outside the request goroutine, where net/http cannot
// recover a panic.
func TestWhoamiPanicIsAnError(t *testing.T) {
	v := kratos.NewValidator(kratos.NewClient("http://kratos.example.com", &http.Client{Transport: panicTransport{}}), 0, nil)
	if _, err := v.Session(t.Context(), "cookie"); err == nil || errors.Is(err, kratos.ErrNoSession) {
		t.Fatalf("err = %v, want a failure that is not \"signed out\"", err)
	}
}
