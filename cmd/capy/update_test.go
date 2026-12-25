package main

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestFollow(t *testing.T) {
	const (
		gone    = ""  // the connection ends
		silent  = "-" // it stays, and nobody answers there any more
		refuse  = "no"
		forgot  = "who" // the session is over
		session = `{"session":"after"}`
		restart = `{"version":"one","slot":"A","state":"restarting","other":"two"}`
		trial   = `{"version":"two","slot":"B","state":"trial","seconds_left":59,"other":"one"}`
		kept    = `{"version":"two","slot":"B","state":"kept","other":"one"}`
		back    = `{"version":"one","slot":"A","state":"kept","other":"two","taken_back":"two","reason":"it crashed"}`
		nothing = `{"version":"one","slot":"A","state":"kept","other":"two"}`
	)
	for name, tc := range map[string]struct {
		answers []string
		want    string
	}{
		"good":       {[]string{restart, gone, trial, trial, gone, kept}, ""},
		"silent":     {[]string{restart, silent, trial, kept}, ""},
		"taken back": {[]string{restart, gone, restart, back}, "version two was taken back: it crashed"},
		"later":      {[]string{gone, trial, silent, back}, "version two was taken back: it crashed"},
		"no reason":  {[]string{gone, nothing}, "nobody knows why"},
		"no answer":  {[]string{gone}, "does not answer"},
		"forgotten":  {[]string{restart, gone, forgot, session, trial, trial, gone, kept}, ""},
		"refused":    {[]string{refuse}, "wrong password"},
	} {
		at, dead := 0, map[string]bool{}
		server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			answer := silent
			if !dead[r.RemoteAddr] {
				answer = tc.answers[min(at, len(tc.answers)-1)]
				at++
			}
			if answer == session != (r.Method == "POST") && answer != refuse {
				t.Errorf("%s: %s %s, not %q", name, r.Method, r.URL, answer)
			}
			switch answer {
			case gone:
				panic(http.ErrAbortHandler)
			case silent:
				dead[r.RemoteAddr] = true
				<-r.Context().Done()
			case forgot:
				http.Error(w, "log in again", http.StatusUnauthorized)
			case refuse:
				http.Error(w, "wrong password", http.StatusUnauthorized)
			default:
				w.Write([]byte(answer))
			}
		}))
		server.EnableHTTP2 = true
		server.StartTLS()
		dial := func() *client {
			return &client{base: server.URL, session: "before", http: &http.Client{Transport: &http.Transport{
				TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, ForceAttemptHTTP2: true}}}
		}
		err := follow(dial, "password", "A", time.Millisecond, 100*time.Millisecond, time.Second)
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s: %v", name, err)
		}
		server.Close()
	}
}
