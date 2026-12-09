// SPDX-License-Identifier: GPL-3.0-only

package edge

import (
	"regexp"
	"strings"
	"testing"

	"github.com/anne-skydancer/shostakovich/control/internal/state"
)

// TestStreamProxyIsListenOnly checks that every rendered stream location,
// on both the HTTP and HTTPS servers, refuses Icecast's admin pages and any
// method other than GET/HEAD (SOURCE and PUT are how a source connects).
func TestStreamProxyIsListenOnly(t *testing.T) {
	stations := []state.Station{
		{Slug: "symphony", IcecastLoopbackPort: 18000},
		{Slug: "jazz", IcecastLoopbackPort: 18010},
	}
	for _, tls := range []bool{false, true} {
		in := NginxPlatformInput{
			PublicHost: "radio.example.org",
			RuntimeDir: "/var/run/shostakovich",
			Stations:   stations,
		}
		if tls {
			in.TLSCertPath = "/usr/local/etc/ssl/fullchain.pem"
			in.TLSKeyPath = "/usr/local/etc/ssl/privkey.pem"
		}
		ngx, err := RenderNginxConfig(in)
		if err != nil {
			t.Fatal(err)
		}
		servers := 1
		if tls {
			servers = 2
		}
		for _, st := range stations {
			admin := "location ^~ /" + st.Slug + "/stream/admin {\n        return 403;\n    }"
			if got := strings.Count(ngx, admin); got != servers {
				t.Fatalf("tls=%v: admin deny for %s appears %d times, want %d:\n%s", tls, st.Slug, got, servers, ngx)
			}
			streamLoc := regexp.MustCompile(`location /` + st.Slug + `/stream/ \{\n\s+limit_except GET HEAD \{\n\s+deny all;\n\s+\}\n\s+proxy_pass`)
			if got := len(streamLoc.FindAllString(ngx, -1)); got != servers {
				t.Fatalf("tls=%v: GET/HEAD-only stream location for %s appears %d times, want %d:\n%s", tls, st.Slug, got, servers, ngx)
			}
		}
	}
}
