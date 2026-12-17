// Command baseprobe qualifies a deployment base's filesystem for the AMOS
// recovery-key custody boundary before an operator provisions keys there.
// It calls the public AMOS diagnostic on a caller-supplied scratch directory
// and exits non-zero when the base is incompatible. It performs no key I/O
// and grants no admission; the host's Open/Native boundary remains authoritative.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/ajent-social/amos/recovery/filestore"
)

func main() {
	dir := flag.String("dir", "", "existing scratch directory on the target filesystem (absolute path)")
	flag.Parse()
	if *dir == "" {
		fmt.Fprintln(os.Stderr, "baseprobe: -dir <absolute scratch directory> required")
		os.Exit(2)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	report, err := filestore.ProbeCustodyBase(ctx, *dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "baseprobe: probe failed:", err)
		os.Exit(1)
	}
	fmt.Printf("baseprobe: %+v\n", report)
	if !report.Compatible {
		fmt.Fprintln(os.Stderr, "baseprobe: base incompatible with the custody boundary; do not provision keys here")
		os.Exit(1)
	}
	fmt.Println("baseprobe: base compatible")
}
