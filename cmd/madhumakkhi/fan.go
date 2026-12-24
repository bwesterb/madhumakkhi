package main

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/bwesterb/madhumakkhi"
)

// fanRequest reads "auto", one of the fan's own speeds, or a percentage.
func fanRequest(s string) (madhumakkhi.FanRequest, error) {
	if s == "auto" {
		return madhumakkhi.FanRequest{Auto: true}, nil
	}
	n, err := strconv.Atoi(strings.TrimSuffix(s, "%"))
	if p, ok := map[int]int{1: 30, 2: 50, 3: 90, 4: 100}[n]; ok && !strings.HasSuffix(s, "%") {
		n = p
	}
	if err != nil || n < 20 || n > 100 {
		return madhumakkhi.FanRequest{}, fmt.Errorf("fan %q: want 1 to 4, 20%% to 100%%, or auto", s)
	}
	return madhumakkhi.FanRequest{Percent: n}, nil
}

// fan shows the ventilation, or sets it.
func fan(ctx context.Context, socket string, args []string) error {
	c := madhumakkhi.NewClient(socket)
	if len(args) > 0 {
		req, err := fanRequest(args[0])
		if err != nil {
			return err
		}
		return c.SetFan(ctx, req)
	}
	f, err := c.Fan(ctx)
	if err != nil {
		return err
	}
	if f.Host == "" {
		return fmt.Errorf("no [fan] in the config")
	}
	fmt.Printf("fan        %d%%, seen %s\n", f.Percent, madhumakkhi.Ago(f.Seen, time.Now()))
	if f.Chosen != 0 {
		fmt.Printf("chosen     %d%% until %s\n", f.Chosen, f.Until.Local().Format("15:04"))
	}
	fmt.Printf("automatic  %d%%: %s\n", f.Auto, f.Reason)
	return nil
}
