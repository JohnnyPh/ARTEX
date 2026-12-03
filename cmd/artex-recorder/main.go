package main

import (
	"fmt"
	"log"
	"net"
	"os"
	"strings"
	"time"

	"github.com/Autumn-27/artex/traffic"
)

const defaultAddr = ":3129"

func envOr(name, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(name)); value != "" {
		return value
	}
	return fallback
}

func health(addr string) error {
	conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		return err
	}
	return conn.Close()
}

func main() {
	if len(os.Args) == 3 && os.Args[1] == "health" {
		if err := health(os.Args[2]); err != nil {
			log.Printf("[recorder] unhealthy: %v", err)
			os.Exit(1)
		}
		return
	}

	taskID := strings.TrimSpace(os.Getenv("ARTEX_TASK_ID"))
	if taskID == "" {
		log.Fatal("[recorder] ARTEX_TASK_ID is required")
	}
	upstream := strings.TrimSpace(os.Getenv("ARTEX_RECORDER_UPSTREAM"))
	if upstream == "" {
		log.Fatal("[recorder] ARTEX_RECORDER_UPSTREAM is required")
	}
	dir := envOr("ARTEX_RECORDER_DIR", "/traffic")
	addr := envOr("ARTEX_RECORDER_ADDR", defaultAddr)

	recorder, err := traffic.Open(dir, addr)
	if err != nil {
		log.Fatalf("[recorder] open store: %v", err)
	}
	if err := recorder.SetIDPrefix("task-" + taskID); err != nil {
		log.Fatalf("[recorder] id prefix: %v", err)
	}
	if err := recorder.SetUpstreamProxy(upstream); err != nil {
		log.Fatalf("[recorder] upstream: %v", err)
	}
	log.Printf("[recorder] task=%s listen=%s upstream=%s store=%s", taskID, addr, upstream, dir)
	if err := recorder.Start(); err != nil {
		log.Fatal(fmt.Errorf("[recorder] stopped: %w", err))
	}
}
