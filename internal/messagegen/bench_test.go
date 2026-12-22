package messagegen

import "testing"

func BenchmarkMessageRead(b *testing.B) {
	m := Generate(Spec{MessageSeed: 2, Size: 1 << 20, From: "a@b.com", To: "c@d.com"})
	buf := make([]byte, 32*1024)
	b.SetBytes(m.Size())
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for off := int64(0); off < m.Size(); off += int64(len(buf)) {
			_, _ = m.ReadAt(buf, off)
		}
	}
}
