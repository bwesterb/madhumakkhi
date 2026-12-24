package madhumakkhi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/bwesterb/madhumakkhi/znp"
)

// ZNPRequest is the body of POST /znp: one MT command, in hex.
type ZNPRequest struct {
	Cmd  string `json:"cmd"`  // CMD0 and CMD1, e.g. "21 02"
	Data string `json:"data"` // may be empty
}

// ZNPResponse is the answer to POST /znp: the SRSP to an SREQ, or empty
// for an AREQ, which has no response.
type ZNPResponse struct {
	Cmd  string `json:"cmd,omitempty"`
	Name string `json:"name,omitempty"`
	Data string `json:"data,omitempty"`
}

// Status is the answer to GET /status.
type Status struct {
	Device  string         `json:"device"`
	Started time.Time      `json:"started"`
	Version Version        `json:"firmware"`
	Network *NetworkParams `json:"network,omitempty"` // without the key
}

// Handler returns the API's HTTP handler.
func (d *Daemon) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /status", d.handleStatus)
	mux.HandleFunc("POST /znp", d.handleZNP)
	mux.HandleFunc("GET /events", d.handleEvents)
	mux.HandleFunc("GET /devices", d.handleDevices)
	mux.HandleFunc("GET /rooms", d.handleRooms)
	mux.HandleFunc("GET /boiler", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, http.StatusOK, d.Boiler()) })
	mux.HandleFunc("POST /rooms/{name}", d.handleSetRoom)
	mux.HandleFunc("GET /switches", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, http.StatusOK, d.Switches()) })
	mux.HandleFunc("POST /switches/{name}", d.handleSetSwitch)
	mux.HandleFunc("GET /fan", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, http.StatusOK, d.Fan()) })
	mux.HandleFunc("POST /fan", d.handleSetFan)
	return mux
}

// Serve serves the API on a Unix socket until ctx is done.
func (d *Daemon) Serve(ctx context.Context, socket string) error {
	if err := os.Remove(socket); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	l, err := net.Listen("unix", socket)
	if err != nil {
		return err
	}
	// Access is by file permission: the owner and the group.
	if err := os.Chmod(socket, 0o660); err != nil {
		l.Close()
		return err
	}
	srv := &http.Server{Handler: d.Handler()}
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		srv.Shutdown(shutdownCtx)
	}()
	if err := srv.Serve(l); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, code int, err error) {
	writeJSON(w, code, map[string]string{"error": err.Error()})
}

func (d *Daemon) handleStatus(w http.ResponseWriter, r *http.Request) {
	st := Status{Device: d.Device, Started: d.started, Version: d.version}
	if n := d.network; n != nil {
		ext := make([]string, 8)
		for i, b := range n.extPan {
			ext[i] = fmt.Sprintf("%02x", b)
		}
		st.Network = &NetworkParams{
			Channel:       n.channel,
			PanID:         fmt.Sprintf("0x%04x", n.panID),
			ExtendedPanID: strings.Join(ext, ":"),
		}
	}
	writeJSON(w, http.StatusOK, st)
}

func (d *Daemon) handleZNP(w http.ResponseWriter, r *http.Request) {
	var req ZNPRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	cmd, err := parseHex(req.Cmd)
	if err != nil || len(cmd) != 2 {
		writeError(w, http.StatusBadRequest, fmt.Errorf("cmd %q: want two hex bytes", req.Cmd))
		return
	}
	data, err := parseHex(req.Data)
	if err != nil {
		writeError(w, http.StatusBadRequest, fmt.Errorf("data: %w", err))
		return
	}
	f := znp.Frame{Cmd0: cmd[0], Cmd1: cmd[1], Data: data}
	log.Printf("api: %s", logString(f))

	switch f.Type() {
	case znp.SREQ:
		rsp, err := d.conn.Request(r.Context(), f)
		var rpc *znp.RPCError
		switch {
		case errors.As(err, &rpc):
			writeError(w, http.StatusUnprocessableEntity, err)
		case err != nil:
			writeError(w, http.StatusGatewayTimeout, err)
		default:
			writeJSON(w, http.StatusOK, ZNPResponse{
				Cmd:  fmt.Sprintf("%02x %02x", rsp.Cmd0, rsp.Cmd1),
				Name: rsp.Name(),
				Data: hexString(rsp.Data),
			})
		}
	case znp.AREQ:
		if err := d.conn.Send(f); err != nil {
			writeError(w, http.StatusBadGateway, err)
			return
		}
		writeJSON(w, http.StatusOK, ZNPResponse{})
	default:
		writeError(w, http.StatusBadRequest, fmt.Errorf("cmd %q: only SREQ (0x2_) and AREQ (0x4_) can be sent", req.Cmd))
	}
}

func (d *Daemon) handleEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, errors.New("streaming not supported"))
		return
	}
	ch := d.events.subscribe()
	defer d.events.unsubscribe(ch)
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()
	enc := json.NewEncoder(w)
	for {
		select {
		case e := <-ch:
			if err := enc.Encode(e); err != nil {
				return
			}
			flusher.Flush()
		case <-r.Context().Done():
			return
		case <-d.conn.Done():
			return
		}
	}
}

func (d *Daemon) handleRooms(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, d.Rooms())
}

func (d *Daemon) handleSetRoom(w http.ResponseWriter, r *http.Request) {
	var req RoomRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	req.Source = "api"
	if err := d.SetRoom(r.PathValue("name"), req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{})
}

func (d *Daemon) handleDevices(w http.ResponseWriter, r *http.Request) {
	l := d.live.status(d.devices.list())
	for i := range l {
		l[i].FailedNudges = d.rooms.failedNudges(uint16(l[i].Short))
	}
	writeJSON(w, http.StatusOK, l)
}

func (d *Daemon) handleSetSwitch(w http.ResponseWriter, r *http.Request) {
	var req SwitchRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if err := d.SetSwitch(r.PathValue("name"), req.On); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{})
}

func (d *Daemon) handleSetFan(w http.ResponseWriter, r *http.Request) {
	var req FanRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	req.Source = "api"
	if err := d.SetFan(req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{})
}
