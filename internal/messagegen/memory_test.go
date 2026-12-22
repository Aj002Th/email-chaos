package messagegen

import "testing"

func TestStreamingReadChunksAllocs(t *testing.T) {
	m := Generate(Spec{UserSeed: 1, MessageSeed: 2, Size: 4 << 20, From: "a@b.com", To: "c@d.com"})
	buf := make([]byte, 32*1024)
	allocs := testing.AllocsPerRun(2, func() {
		for off := int64(0); off < m.Size(); off += int64(len(buf)) {
			_, _ = m.ReadAt(buf, off)
		}
	})
	if allocs > 1 {
		t.Fatalf("streaming ReadAt allocated %v times per full read", allocs)
	}
}
