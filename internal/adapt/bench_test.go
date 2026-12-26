package adapt

import (
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-remote/internal/wire"
)

func BenchmarkController_Update(b *testing.B) {
	c := New(Config{})
	c.SetMax(8_000_000)
	now := time.Unix(1_700_000_000, 0)
	st := wire.Stats{RTT: 10 * time.Millisecond, RTTs: 1}
	c.Update(now, st)
	b.ReportAllocs()
	b.ResetTimer()
	for i := range b.N {
		now = now.Add(250 * time.Millisecond)
		st.RTTs = uint64(i + 2)
		st.Pictures += 15
		st.Bytes += 200_000
		st.Delay += 15 * time.Millisecond
		st.Busy += 20 * time.Millisecond
		c.Update(now, st)
	}
}
