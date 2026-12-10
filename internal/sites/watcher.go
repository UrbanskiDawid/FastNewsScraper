package sites

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"time"
)

// Watch loads path, calls onChange with it, then re-reads the file every
// interval and calls onChange again whenever its content changes and is
// valid. An invalid or missing file at startup is an error; later on it is
// logged and the current sites are kept.
func Watch(ctx context.Context, path string, interval time.Duration, onChange func(*Config)) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	cfg, err := Parse(raw)
	if err != nil {
		return err
	}
	onChange(cfg)

	go func() {
		var bad []byte
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			next, err := os.ReadFile(path)
			if err != nil || bytes.Equal(next, raw) || bytes.Equal(next, bad) {
				continue
			}
			cfg, err := Parse(next)
			if err != nil {
				bad = next // log each bad version once
				slog.Error("sites.yaml invalid, keeping current sites", "err", err)
				continue
			}
			raw = next
			slog.Info("sites.yaml reloaded", "sites", len(cfg.Sites))
			onChange(cfg)
		}
	}()
	return nil
}
