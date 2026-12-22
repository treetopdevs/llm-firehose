package spool

import (
	"strings"
	"testing"
	"time"
)

func BenchmarkAppend(b *testing.B) {
	for _, size := range []struct {
		name  string
		bytes int
	}{{"small", 200}, {"64KiB", 64 << 10}, {"1MiB", 1 << 20}} {
		b.Run(size.name, func(b *testing.B) {
			w := NewWriter(b.TempDir())
			defer w.Close()
			ev := mkEvent(0, time.Date(2026, 7, 2, 10, 0, 0, 0, time.UTC))
			ev.Summary = strings.Repeat("x", size.bytes)
			b.ReportAllocs()
			for b.Loop() {
				if _, err := w.Append(ev); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
