package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/urfave/cli/v3"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/storage/objstore"
)

// `gitstack-server storage time-reads` times downloads from the bucket
// (docs/design/2026-10-24-storage-performance.md, measurement 3): run in
// the server's container over `railway ssh`, it gives the bucket's read
// latency and throughput from where production runs. It only reads, and
// can run beside a serving server.

// bucketReader is the part of objstore.Store the timing uses: no call
// that writes.
type bucketReader interface {
	Get(ctx context.Context, key string) (io.ReadCloser, error)
	GetRange(ctx context.Context, key string, offset, n int64) (io.ReadCloser, error)
	List(ctx context.Context, prefix string, fn func(objstore.Object) error) error
}

func timeReadsCommand() *cli.Command {
	return &cli.Command{
		Name: "time-reads",
		Usage: "Time downloads of existing packs from the bucket: the largest, the median and the smallest, whole, " +
			"and the largest in ranged parts at once. Reads only",
		Flags: []cli.Flag{
			&cli.IntFlag{Name: "rounds", Value: 3, Usage: "downloads of each pack"},
			&cli.IntFlag{Name: "parts", Value: 4, Usage: "ranged parts the largest pack is split into, downloaded at once"},
		},
		Action: func(ctx context.Context, c *cli.Command) error {
			rt, err := config.LoadRuntime()
			if err != nil {
				return fmt.Errorf("runtime config: %w", err)
			}
			sc := rt.Config.Storage
			if sc.ConfigError != "" {
				return fmt.Errorf("time-reads reads the bucket: %s", sc.ConfigError)
			}
			if sc.ObjStore == "" {
				return errors.New("time-reads reads the bucket: set GITSTACK_OBJSTORE and its AWS_* variables, as the server runs with them")
			}
			objs, err := objstore.Open(sc.ObjStore, os.Getenv)
			if err != nil {
				return err
			}
			return timeReads(ctx, objs, int(c.Int("rounds")), int(c.Int("parts")), os.Stdout)
		},
	}
}

// timeReads lists the packs, then times rounds whole downloads of the
// largest, the median and the smallest, and rounds downloads of the
// largest as parts ranges at once. The first download pays for the
// connection; later ones reuse it.
func timeReads(ctx context.Context, objs bucketReader, rounds, parts int, w io.Writer) error {
	if rounds < 1 || parts < 1 {
		return errors.New("time-reads: --rounds and --parts must be at least 1")
	}
	start := time.Now()
	var packs []objstore.Object
	if err := objs.List(ctx, "repos/", func(o objstore.Object) error {
		if strings.HasSuffix(o.Key, ".pack") {
			packs = append(packs, o)
		}
		return nil
	}); err != nil {
		return fmt.Errorf("list the packs: %w", err)
	}
	fmt.Fprintf(w, "list: %d packs in %s\n", len(packs), millis(time.Since(start)))
	if len(packs) == 0 {
		return errors.New("time-reads: the bucket holds no packs")
	}
	slices.SortStableFunc(packs, func(a, b objstore.Object) int { return cmp.Compare(b.Size, a.Size) })
	picked := []objstore.Object{packs[0]}
	for _, o := range []objstore.Object{packs[len(packs)/2], packs[len(packs)-1]} {
		if !slices.ContainsFunc(picked, func(p objstore.Object) bool { return p.Key == o.Key }) {
			picked = append(picked, o)
		}
	}
	for _, o := range picked {
		for i := range rounds {
			first, total, n, err := download(ctx, objs, o.Key)
			if err != nil {
				return fmt.Errorf("download %s: %w", o.Key, err)
			}
			fmt.Fprintf(w, "get   %9s  round %d: first byte %s, whole %s, %s\n",
				humanSize(n), i+1, millis(first), millis(total), rate(n, total))
		}
	}
	big := picked[0]
	for i := range rounds {
		total, err := downloadParts(ctx, objs, big, parts)
		if err != nil {
			return fmt.Errorf("ranged download %s: %w", big.Key, err)
		}
		fmt.Fprintf(w, "range %9s  round %d: %d parts at once, whole %s, %s\n",
			humanSize(big.Size), i+1, parts, millis(total), rate(big.Size, total))
	}
	return nil
}

// download reads key to the end and returns the time to its first byte,
// the time to its last and its length.
func download(ctx context.Context, objs bucketReader, key string) (first, total time.Duration, n int64, err error) {
	start := time.Now()
	rc, err := objs.Get(ctx, key)
	if err != nil {
		return 0, 0, 0, err
	}
	defer rc.Close()
	buf := make([]byte, 64<<10)
	for {
		k, rerr := rc.Read(buf)
		if k > 0 && n == 0 {
			first = time.Since(start)
		}
		n += int64(k)
		if rerr == io.EOF {
			return first, time.Since(start), n, nil
		}
		if rerr != nil {
			return 0, 0, 0, rerr
		}
	}
}

// downloadParts reads o as parts ranges at once and returns the time
// until the last one ends.
func downloadParts(ctx context.Context, objs bucketReader, o objstore.Object, parts int) (time.Duration, error) {
	size := (o.Size + int64(parts) - 1) / int64(parts)
	start := time.Now()
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		errs []error
		got  int64
	)
	for off := int64(0); off < o.Size; off += size {
		wg.Go(func() {
			rc, err := objs.GetRange(ctx, o.Key, off, min(size, o.Size-off))
			if err == nil {
				var n int64
				n, err = io.Copy(io.Discard, rc)
				rc.Close()
				mu.Lock()
				got += n
				mu.Unlock()
			}
			if err != nil {
				mu.Lock()
				errs = append(errs, err)
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return 0, err
	}
	if got != o.Size {
		return 0, fmt.Errorf("read %d bytes of %d", got, o.Size)
	}
	return time.Since(start), nil
}

// millis renders d in milliseconds to a tenth: a GET can take under one.
func millis(d time.Duration) string { return fmt.Sprintf("%.1f ms", float64(d.Microseconds())/1000) }

func rate(n int64, d time.Duration) string {
	if d <= 0 {
		return "-"
	}
	return fmt.Sprintf("%.1f MB/s", float64(n)/1e6/d.Seconds())
}

func humanSize(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KiB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}
