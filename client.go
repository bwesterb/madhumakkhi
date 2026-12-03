package madhumakkhi

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
)

// Client talks to a daemon over its Unix socket.
type Client struct {
	http *http.Client
}

// NewClient returns a client for the daemon listening on socket.
func NewClient(socket string) *Client {
	return &Client{http: &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socket)
		},
	}}}
}

// The host part is ignored: every request goes to the socket.
const base = "http://madhumakkhi"

func (c *Client) do(ctx context.Context, method, path string, body, out any) error {
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, r)
	if err != nil {
		return err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error string `json:"error"`
		}
		if json.NewDecoder(resp.Body).Decode(&e) == nil && e.Error != "" {
			return fmt.Errorf("daemon: %s", e.Error)
		}
		return fmt.Errorf("daemon: %s", resp.Status)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// Status returns the daemon's status.
func (c *Client) Status(ctx context.Context) (Status, error) {
	var s Status
	err := c.do(ctx, http.MethodGet, "/status", nil, &s)
	return s, err
}

// ZNP sends one MT command to the stick.
func (c *Client) ZNP(ctx context.Context, req ZNPRequest) (ZNPResponse, error) {
	var r ZNPResponse
	err := c.do(ctx, http.MethodPost, "/znp", req, &r)
	return r, err
}

// Events calls fn for every event until ctx is done or the stream ends.
func (c *Client) Events(ctx context.Context, fn func(Event)) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/events", nil)
	if err != nil {
		return err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("daemon: %s", resp.Status)
	}
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		var e Event
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			return err
		}
		fn(e)
	}
	if ctx.Err() != nil {
		return nil
	}
	return sc.Err()
}

// Devices returns the devices with what the daemon last heard from them.
func (c *Client) Devices(ctx context.Context) ([]DeviceStatus, error) {
	var l []DeviceStatus
	err := c.do(ctx, http.MethodGet, "/devices", nil, &l)
	return l, err
}

// Rooms returns the rooms with knobs.
func (c *Client) Rooms(ctx context.Context) ([]Room, error) {
	var l []Room
	err := c.do(ctx, http.MethodGet, "/rooms", nil, &l)
	return l, err
}

// SetRoom changes a room's target or mode.
func (c *Client) SetRoom(ctx context.Context, name string, req RoomRequest) error {
	var out struct{}
	return c.do(ctx, http.MethodPost, "/rooms/"+url.PathEscape(name), req, &out)
}

// Boiler returns what the daemon knows about the boiler.
func (c *Client) Boiler(ctx context.Context) (BoilerStatus, error) {
	var b BoilerStatus
	err := c.do(ctx, http.MethodGet, "/boiler", nil, &b)
	return b, err
}

// Switches returns the switches.
func (c *Client) Switches(ctx context.Context) ([]Switch, error) {
	var l []Switch
	err := c.do(ctx, http.MethodGet, "/switches", nil, &l)
	return l, err
}

// SetSwitch switches a switch on or off.
func (c *Client) SetSwitch(ctx context.Context, name string, on bool) error {
	var out struct{}
	return c.do(ctx, http.MethodPost, "/switches/"+url.PathEscape(name), SwitchRequest{On: on}, &out)
}
