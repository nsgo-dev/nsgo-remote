package audio

import "testing"

func BenchmarkConverter_Stereo48k_Float32(b *testing.B) {
	const n = 480
	in := make([]float32, n*2)
	for i := range in {
		in[i] = float32(i%100) * 0.01
	}
	c := converter{channels: 2, rate: 48000, format: sampleFloat32}
	dst := make([]float32, 0, n*2)
	b.SetBytes(int64(len(in) * 4))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		at := c.readFloat32(in)
		dst = c.convert(dst[:0], n, at)
	}
}

func BenchmarkConverter_Stereo48k_Int16(b *testing.B) {
	const n = 480
	in := make([]int16, n*2)
	for i := range in {
		in[i] = int16(i * 13)
	}
	c := converter{channels: 2, rate: 48000, format: sampleInt16}
	dst := make([]float32, 0, n*2)
	b.SetBytes(int64(len(in) * 2))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		at := c.readInt16(in)
		dst = c.convert(dst[:0], n, at)
	}
}

func BenchmarkConverter_Stereo44100To48000_Float32(b *testing.B) {
	const n = 441
	in := make([]float32, n*2)
	for i := range in {
		in[i] = float32(i%100) * 0.01
	}
	c := converter{channels: 2, rate: 44100, format: sampleFloat32}
	dst := make([]float32, 0, 512*2)
	b.SetBytes(int64(len(in) * 4))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		at := c.readFloat32(in)
		dst = c.convert(dst[:0], n, at)
	}
}

func BenchmarkConverter_Surround51_48k_Float32(b *testing.B) {
	const n = 480
	in := make([]float32, n*6)
	for i := range in {
		in[i] = float32(i%100) * 0.005
	}
	c := converter{channels: 6, rate: 48000, format: sampleFloat32}
	dst := make([]float32, 0, n*2)
	b.SetBytes(int64(len(in) * 4))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		at := c.readFloat32(in)
		dst = c.convert(dst[:0], n, at)
	}
}

func BenchmarkConverter_Interleaved_Stereo48k_Float32(b *testing.B) {
	const n = 480
	in := make([]float32, n*2)
	for i := range in {
		in[i] = float32(i%100) * 0.01
	}
	c := converter{channels: 2, rate: 48000, format: sampleFloat32}
	dst := make([]float32, 0, n*2)
	b.SetBytes(int64(len(in) * 4))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		dst = c.convertInterleavedFloat32(dst[:0], in, n)
	}
}

func BenchmarkConverter_Interleaved_Stereo48k_Int16(b *testing.B) {
	const n = 480
	in := make([]int16, n*2)
	for i := range in {
		in[i] = int16(i * 13)
	}
	c := converter{channels: 2, rate: 48000, format: sampleInt16}
	dst := make([]float32, 0, n*2)
	b.SetBytes(int64(len(in) * 2))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		dst = c.convertInterleavedInt16(dst[:0], in, n)
	}
}

func BenchmarkConverter_Interleaved_Stereo44100To48000_Float32(b *testing.B) {
	const n = 441
	in := make([]float32, n*2)
	for i := range in {
		in[i] = float32(i%100) * 0.01
	}
	c := converter{channels: 2, rate: 44100, format: sampleFloat32}
	dst := make([]float32, 0, 512*2)
	b.SetBytes(int64(len(in) * 4))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		dst = c.convertInterleavedFloat32(dst[:0], in, n)
	}
}

func BenchmarkConverter_Interleaved_Stereo44100To48000_Int16(b *testing.B) {
	const n = 441
	in := make([]int16, n*2)
	for i := range in {
		in[i] = int16(i * 13)
	}
	c := converter{channels: 2, rate: 44100, format: sampleInt16}
	dst := make([]float32, 0, 512*2)
	b.SetBytes(int64(len(in) * 2))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		dst = c.convertInterleavedInt16(dst[:0], in, n)
	}
}

func BenchmarkConverter_Planar_Stereo48k_Float32(b *testing.B) {
	const n = 480
	p0 := make([]float32, n)
	p1 := make([]float32, n)
	for i := range n {
		p0[i] = float32(i%100) * 0.01
		p1[i] = -p0[i]
	}
	planes := [][]float32{p0, p1}
	c := converter{channels: 2, rate: 48000, format: sampleFloat32}
	dst := make([]float32, 0, n*2)
	b.SetBytes(int64(n * 2 * 4))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		dst = c.convertPlanarFloat32(dst[:0], planes, n)
	}
}

func BenchmarkConverter_Planar_Stereo44100To48000_Float32(b *testing.B) {
	const n = 441
	p0 := make([]float32, n)
	p1 := make([]float32, n)
	for i := range n {
		p0[i] = float32(i%100) * 0.01
		p1[i] = -p0[i]
	}
	planes := [][]float32{p0, p1}
	c := converter{channels: 2, rate: 44100, format: sampleFloat32}
	dst := make([]float32, 0, 512*2)
	b.SetBytes(int64(n * 2 * 4))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		dst = c.convertPlanarFloat32(dst[:0], planes, n)
	}
}

func BenchmarkConverter_Interleaved_Stereo48k_Int32(b *testing.B) {
	const n = 480
	in := make([]int32, n*2)
	for i := range in {
		in[i] = int32(i * 16777213)
	}
	c := converter{channels: 2, rate: 48000, format: sampleInt32}
	dst := make([]float32, 0, n*2)
	b.SetBytes(int64(len(in) * 4))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		dst = c.convertInterleavedInt32(dst[:0], in, n)
	}
}

func BenchmarkConverter_Interleaved_Surround51_48k_Float32(b *testing.B) {
	const n = 480
	in := make([]float32, n*6)
	for i := range in {
		in[i] = float32(i%100) * 0.005
	}
	c := converter{channels: 6, rate: 48000, format: sampleFloat32}
	dst := make([]float32, 0, n*2)
	b.SetBytes(int64(len(in) * 4))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		dst = c.convertInterleavedFloat32(dst[:0], in, n)
	}
}

func BenchmarkConverter_Planar_Surround51_48k_Float32(b *testing.B) {
	const n = 480
	planes := make([][]float32, 6)
	for ch := range 6 {
		planes[ch] = make([]float32, n)
		for i := range n {
			planes[ch][i] = float32((i+ch*17)%100) * 0.005
		}
	}
	c := converter{channels: 6, rate: 48000, format: sampleFloat32}
	dst := make([]float32, 0, n*2)
	b.SetBytes(int64(n * 6 * 4))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		dst = c.convertPlanarFloat32(dst[:0], planes, n)
	}
}

func BenchmarkConverter_Interleaved_Surround51_48k_Int16(b *testing.B) {
	const n = 480
	in := make([]int16, n*6)
	for i := range in {
		in[i] = int16(i * 13)
	}
	c := converter{channels: 6, rate: 48000, format: sampleInt16}
	dst := make([]float32, 0, n*2)
	b.SetBytes(int64(len(in) * 2))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		dst = c.convertInterleavedInt16(dst[:0], in, n)
	}
}

func BenchmarkConverter_Interleaved_Stereo44100To48000_Int32(b *testing.B) {
	const n = 441
	in := make([]int32, n*2)
	for i := range in {
		in[i] = int32(i * 16777213)
	}
	c := converter{channels: 2, rate: 44100, format: sampleInt32}
	dst := make([]float32, 0, 512*2)
	b.SetBytes(int64(len(in) * 4))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		dst = c.convertInterleavedInt32(dst[:0], in, n)
	}
}
