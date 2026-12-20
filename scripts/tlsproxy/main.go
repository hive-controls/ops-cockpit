// Command tlsproxy is a helper of the browser tests, never shipped: an https reverse proxy on a loopback port in front
// of a plain-HTTP test server. Safari (Playwright's WebKit) keeps no Secure cookie from http://127.0.0.1, and the
// session cookie is always Secure, so the WebKit project reaches its servers through this proxy. The certificate is
// net/http/httptest's built-in one for 127.0.0.1, held in memory: nothing is written to disk. The test server runs
// with --behind-tls-proxy and the proxy's https address as its public origin.
//
//	go run ./scripts/tlsproxy -listen 127.0.0.1:18990 -to 127.0.0.1:19000
package main

import (
	"flag"
	"fmt"
	"log"
	"net"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/signal"
)

func main() {
	listen := flag.String("listen", "", "loopback host:port to serve https on")
	to := flag.String("to", "", "host:port of the plain-HTTP server behind it")
	flag.Parse()
	host, _, err := net.SplitHostPort(*listen)
	if err != nil || *to == "" || !net.ParseIP(host).IsLoopback() {
		log.Fatal("tlsproxy: -listen must be a loopback host:port and -to is required")
	}
	proxy := httputil.NewSingleHostReverseProxy(&url.URL{Scheme: "http", Host: *to})
	proxy.FlushInterval = -1 // the event stream passes through as it is written
	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		log.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(proxy)
	_ = srv.Listener.Close()
	srv.Listener = ln
	srv.StartTLS()
	defer srv.Close()
	fmt.Println("tlsproxy: serving", srv.URL)
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt)
	<-stop
}
