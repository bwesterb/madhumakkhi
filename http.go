package madhumakkhi

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"time"
)

// The LAN API: GET /switches and POST /switches/{name} over TCP, for
// other machines (braam switches the amplifier), answered only to the
// addresses in [http] allow. Everything else is on the Unix socket only.

// HTTPConfig is the [http] section.
type HTTPConfig struct {
	Listen string   `toml:"listen"` // host:port
	Allow  []string `toml:"allow"`  // client IP addresses
}

func (c HTTPConfig) check() error {
	for _, a := range c.Allow {
		if _, err := netip.ParseAddr(a); err != nil {
			return fmt.Errorf("http: allow %q: %w", a, err)
		}
	}
	return nil
}

// HTTP returns the [http] section of the config.
func (d *Daemon) HTTP() HTTPConfig {
	d.devices.mu.Lock()
	defer d.devices.mu.Unlock()
	if d.devices.cfg == nil {
		return HTTPConfig{}
	}
	return d.devices.cfg.HTTP
}

// LANHandler is the LAN API's handler. The allow list is read at each
// request, so a reloaded config applies at once.
func (d *Daemon) LANHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /switches", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, http.StatusOK, d.Switches()) })
	mux.HandleFunc("POST /switches/{name}", d.handleSetSwitch)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ap, err := netip.ParseAddrPort(r.RemoteAddr)
		if err != nil || !slices.Contains(d.HTTP().Allow, ap.Addr().Unmap().String()) {
			writeError(w, http.StatusForbidden, errors.New("not allowed"))
			return
		}
		mux.ServeHTTP(w, r)
	})
}

// ServeLAN serves the LAN API until ctx is done.
func (d *Daemon) ServeLAN(ctx context.Context, addr string) error {
	l, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: d.LANHandler(), ReadHeaderTimeout: 5 * time.Second}
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		srv.Shutdown(shutdownCtx)
	}()
	log.Printf("http: switches on %s", addr)
	if err := srv.Serve(l); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
