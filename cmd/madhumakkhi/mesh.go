package main

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"flag"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/bwesterb/madhumakkhi"
)

// mesh: the stick's and every router's neighbour table (ZDO Mgmt_Lqi) and
// routing table (ZDO Mgmt_Rtg), found by following the routers in the
// neighbour tables from the stick. End devices (knobs, sensors) have no
// tables of their own: their parent lists them as children.

const (
	cmdLqiReq = "25 31" // ZDO_MGMT_LQI_REQ: dst, start index
	cmdRtgReq = "25 32" // ZDO_MGMT_RTG_REQ: dst, start index
	cmdLqiRsp = "45 b1"
	cmdRtgRsp = "45 b2"

	meshWait = 4 * time.Second // for each page of a table
)

type neighbour struct {
	ieee     uint64
	short    uint16
	devType  byte // 0 coordinator, 1 router, 2 end device
	relation byte // 0 parent, 1 child, 2 sibling, 3 none, 4 previous child
	depth    byte
	lqi      byte
}

type route struct {
	dst, next uint16
	status    byte // 0 active, 1 discovering, 2 discovery failed, 3 inactive, 4 validating
}

// tablePage is one ZDO_MGMT_*_RSP: SrcAddr, Status, total, start, count,
// then count entries of size n.
type tablePage struct {
	src          uint16
	status       byte
	total, start int
	entries      [][]byte
}

func parsePage(b []byte, n int) (tablePage, error) {
	if len(b) < 3 {
		return tablePage{}, fmt.Errorf("short response")
	}
	p := tablePage{src: binary.LittleEndian.Uint16(b), status: b[2]}
	if p.status != 0 {
		return p, nil
	}
	if len(b) < 6 {
		return p, fmt.Errorf("short response")
	}
	p.total, p.start = int(b[3]), int(b[4])
	count := int(b[5])
	b = b[6:]
	if len(b) < count*n {
		return p, fmt.Errorf("%d entries in %d bytes", count, len(b))
	}
	for i := 0; i < count; i++ {
		p.entries = append(p.entries, b[i*n:(i+1)*n])
	}
	return p, nil
}

func parseNeighbour(e []byte) neighbour {
	// extended PAN ID (8), IEEE (8), short (2), type/rx/relation, permit join, depth, LQI
	return neighbour{
		ieee:     binary.LittleEndian.Uint64(e[8:]),
		short:    binary.LittleEndian.Uint16(e[16:]),
		devType:  e[18] & 0x03,
		relation: (e[18] >> 4) & 0x07,
		depth:    e[20],
		lqi:      e[21],
	}
}

func parseRoute(e []byte) route {
	return route{dst: binary.LittleEndian.Uint16(e), status: e[2] & 0x07, next: binary.LittleEndian.Uint16(e[3:])}
}

// mesher sends table requests and waits for their answers.
type mesher struct {
	c       *madhumakkhi.Client
	mu      sync.Mutex
	waiting map[string]chan []byte // by response cmd and source
}

func (m *mesher) key(cmd string, src uint16) string { return fmt.Sprintf("%s %04x", cmd, src) }

func (m *mesher) listen(st *madhumakkhi.EventStream) {
	for {
		e, err := st.Next()
		if err != nil {
			return
		}
		if e.Dir != "in" || (e.Cmd != cmdLqiRsp && e.Cmd != cmdRtgRsp) {
			continue
		}
		b, err := hex.DecodeString(strings.ReplaceAll(e.Data, " ", ""))
		if err != nil || len(b) < 2 {
			continue
		}
		m.mu.Lock()
		ch := m.waiting[m.key(e.Cmd, binary.LittleEndian.Uint16(b))]
		m.mu.Unlock()
		if ch != nil {
			select {
			case ch <- b:
			default:
			}
		}
	}
}

// table reads a whole table of a device, page by page.
func (m *mesher) table(ctx context.Context, req, rsp string, short uint16, n int) ([][]byte, error) {
	ch := make(chan []byte, 4)
	k := m.key(rsp, short)
	m.mu.Lock()
	m.waiting[k] = ch
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		delete(m.waiting, k)
		m.mu.Unlock()
	}()
	var out [][]byte
	for start := 0; ; {
		data := fmt.Sprintf("%02x %02x %02x", byte(short), byte(short>>8), start)
		if _, err := m.c.ZNP(ctx, madhumakkhi.ZNPRequest{Cmd: req, Data: data}); err != nil {
			return out, err
		}
		var p tablePage
		for {
			select {
			case b := <-ch:
				var err error
				if p, err = parsePage(b, n); err != nil {
					return out, err
				}
			case <-time.After(meshWait):
				return out, fmt.Errorf("no answer")
			case <-ctx.Done():
				return out, ctx.Err()
			}
			if p.status != 0 || p.start == start {
				break // an older page arriving late doesn't count
			}
		}
		if p.status == 0x84 {
			return out, fmt.Errorf("not supported by the device")
		} else if p.status != 0 {
			return out, fmt.Errorf("status 0x%02x", p.status)
		}
		out = append(out, p.entries...)
		start += len(p.entries)
		if len(p.entries) == 0 || start >= p.total {
			return out, nil
		}
	}
}

var (
	devTypes  = []string{"stick", "router", "end device", "?"}
	relations = []string{"parent", "child", "sibling", "-", "previous child", "?", "?", "?"}
	routeStat = []string{"active", "discovering", "discovery failed", "inactive", "validating", "?", "?", "?"}
)

// meshNode is the stick or a router, with its tables.
type meshNode struct {
	short      uint16
	neighbours []neighbour
	routes     []route
	nErr, rErr error
}

// collectMesh reads the tables of the stick and every router, in the order
// found.
func collectMesh(ctx context.Context, c *madhumakkhi.Client) ([]*meshNode, error) {
	subCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	st, err := c.Subscribe(subCtx)
	if err != nil {
		return nil, err
	}
	defer st.Close()
	m := &mesher{c: c, waiting: make(map[string]chan []byte)}
	go m.listen(st)

	var out []*meshNode
	queue, seen := []uint16{0}, map[uint16]bool{0: true}
	for len(queue) > 0 {
		n := &meshNode{short: queue[0]}
		queue = queue[1:]
		out = append(out, n)
		raw, err := m.table(ctx, cmdLqiReq, cmdLqiRsp, n.short, 22)
		n.nErr = err
		for _, e := range raw {
			nb := parseNeighbour(e)
			n.neighbours = append(n.neighbours, nb)
			if (nb.devType == 1 || nb.devType == 0) && !seen[nb.short] {
				seen[nb.short] = true
				queue = append(queue, nb.short)
			}
		}
		raw, err = m.table(ctx, cmdRtgReq, cmdRtgRsp, n.short, 5)
		n.rErr = err
		for _, e := range raw {
			n.routes = append(n.routes, parseRoute(e))
		}
	}
	return out, nil
}

func mesh(ctx context.Context, socket string, args []string) error {
	fs := flag.NewFlagSet("mesh", flag.ExitOnError)
	graph := fs.Bool("graph", false, "draw the mesh as an image, inline (kitty graphics protocol: kitty, Ghostty, WezTerm)")
	pngFile := fs.String("png", "", "draw the mesh into this PNG file")
	fs.Parse(args)

	c := madhumakkhi.NewClient(socket)
	devs, err := c.Devices(ctx)
	if err != nil {
		return err
	}
	names := map[uint16]string{0: "stick"}
	for _, d := range devs {
		if d.Name != "" {
			names[uint16(d.Short)] = d.Name
		}
	}
	name := func(s uint16) string {
		if n, ok := names[s]; ok {
			return n
		}
		return fmt.Sprintf("0x%04x", s)
	}
	nodes, err := collectMesh(ctx, c)
	if err != nil {
		return err
	}
	if *graph || *pngFile != "" {
		img, err := drawMesh(nodes, name)
		if err != nil {
			return err
		}
		if *pngFile != "" {
			return os.WriteFile(*pngFile, img, 0o644)
		}
		return kittyImage(os.Stdout, img)
	}

	p := newPalette()
	for i, n := range nodes {
		if i > 0 {
			fmt.Println()
		}
		title := name(n.short)
		if n.short != 0 {
			title += " " + p.c(p.gray, fmt.Sprintf("0x%04x", n.short))
		}
		fmt.Println(p.c(p.bold+p.cyan, title))
		ns := append([]neighbour(nil), n.neighbours...)
		sort.Slice(ns, func(i, j int) bool {
			if ns[i].relation != ns[j].relation {
				return ns[i].relation < ns[j].relation
			}
			return name(ns[i].short) < name(ns[j].short)
		})
		var rows [][]cell
		for _, nb := range ns {
			rows = append(rows, []cell{
				{name(nb.short), p.bold},
				{fmt.Sprintf("0x%04x", nb.short), p.gray},
				{devTypes[min(int(nb.devType), 3)], ""},
				{relations[nb.relation], ""},
				{depth(nb.depth), ""},
				{fmt.Sprint(nb.lqi), p.lqiColor(nb.lqi)},
			})
		}
		if len(rows) > 0 {
			p.printTable([]string{"NEIGHBOUR", "SHORT", "TYPE", "RELATION", "DEPTH", "LQI"}, rows)
		}
		if n.nErr != nil {
			fmt.Println(p.c(p.red, "neighbours: "+n.nErr.Error()))
		}
		rows = nil
		for _, r := range n.routes {
			col := ""
			if r.status != 0 {
				col = p.gray
			}
			rows = append(rows, []cell{{name(r.dst), col}, {name(r.next), col}, {routeStat[r.status], col}})
		}
		if len(rows) > 0 {
			fmt.Println()
			p.printTable([]string{"ROUTE TO", "VIA", "STATUS"}, rows)
		} else if n.rErr == nil {
			fmt.Println(p.c(p.gray, "no routes"))
		}
		if n.rErr != nil {
			fmt.Println(p.c(p.gray, "routes: "+n.rErr.Error()))
		}
	}
	return nil
}

func depth(d byte) string {
	if d == 0xff {
		return "?"
	}
	return fmt.Sprint(d)
}
