package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"

	"github.com/theapemachine/nomagique/physics/sensorium/cluster"
)

type daemonCLI struct {
	out io.Writer
}

func (cli daemonCLI) parseWeights(raw string) ([]float64, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}
	parts := strings.Split(trimmed, ",")
	weights := make([]float64, 0, len(parts))
	for _, p := range parts {
		v, err := strconv.ParseFloat(strings.TrimSpace(p), 64)
		if err != nil || v <= 0 {
			return nil, fmt.Errorf("sensoriumd: invalid positive weight %q", p)
		}
		weights = append(weights, v)
	}
	return weights, nil
}

func (cli daemonCLI) start(args []string) (*cluster.NodeDaemon, string, error) {
	fs := flag.NewFlagSet("sensoriumd", flag.ContinueOnError)
	fs.SetOutput(cli.out)
	listen := fs.String("listen", ":9100", "TCP listen address for Cap'n Proto NodeManager RPC")
	peerHost := fs.String("peer-host", "", "Advertising host/IP for PeerBus direct slab-to-slab TCP links")
	virtual := fs.Int("virtual-devices", 0, "Allow synthesizing this many virtual GPU slots for heterogeneous testing")
	weightsFlag := fs.String("weights", "", "Comma-separated positive scheduling weights per device slot")
	if err := fs.Parse(args); err != nil {
		return nil, "", err
	}
	weights, err := cli.parseWeights(*weightsFlag)
	if err != nil {
		return nil, "", err
	}
	daemon := &cluster.NodeDaemon{}
	addr, err := daemon.Start(cluster.NodeConfig{
		BindAddr:            *listen,
		PeerBindHost:        *peerHost,
		AllowVirtualDevices: *virtual > 0,
		VirtualDeviceCount:  *virtual,
		Weights:             weights,
	})
	if err != nil {
		return nil, "", err
	}
	return daemon, addr, nil
}

func (cli daemonCLI) run(ctx context.Context, args []string) error {
	daemon, addr, err := cli.start(args)
	if err != nil {
		return err
	}
	defer func() { _ = daemon.Close() }()

	_, _ = fmt.Fprintf(cli.out, "sensoriumd listening on %s (%d devices)\n", addr, len(daemon.Devices()))
	for _, d := range daemon.Devices() {
		_, _ = fmt.Fprintf(cli.out, "  device[%d] backend=%s name=%q mem=%d compute=%d weight=%.3f\n",
			d.ID, d.Backend, d.Name, d.MemoryBytes, d.ComputeUnits, d.Weight)
	}

	<-ctx.Done()
	return nil
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	cli := daemonCLI{out: os.Stdout}
	if err := cli.run(ctx, os.Args[1:]); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "%v\n", err)
		os.Exit(1)
	}
}
