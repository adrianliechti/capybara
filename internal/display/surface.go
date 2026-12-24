package display

import "unsafe"

// Surface describes a linear framebuffer. Firmware can supply either
// 32-bit pixels or RGB565 and may put the red and blue channels in either
// order. A row may have padding. All dimensions come from the driver.
type Surface struct {
	Data                 []byte
	Width, Height, Pitch int
	Half, Swapped        bool
}

// Color converts a source pixel to the framebuffer's native format.
func (s *Surface) Color(c uint32) uint32 {
	if s.Swapped {
		c = c&0xff00 | c>>16&255 | c&255<<16
	}
	if s.Half {
		return c>>8&0xf800 | c>>5&0x7e0 | c>>3&0x1f
	}
	return 0xff000000 | c
}

// Blit centers the largest integer multiple of the source that fits.
// Write each row without reading the display memory, which can be uncached.
// The caller checks the source dimensions when it grants the display.
func (s *Surface) Blit(src []uint32, width, height int) {
	scale := min(s.Width/width, s.Height/height)
	left, top := (s.Width-scale*width)/2, (s.Height-scale*height)/2
	for y := range height * scale {
		line := src[(y/scale)*width:][:width]
		row := s.Data[(top+y)*s.Pitch:]
		if s.Half {
			dst := unsafe.Slice((*uint16)(unsafe.Pointer(&row[2*left])), width*scale)
			for x, pixel := range line {
				c := uint16(s.Color(pixel))
				for i := range scale {
					dst[x*scale+i] = c
				}
			}
		} else {
			dst := unsafe.Slice((*uint32)(unsafe.Pointer(&row[4*left])), width*scale)
			for x, pixel := range line {
				c := s.Color(pixel)
				for i := range scale {
					dst[x*scale+i] = c
				}
			}
		}
	}
}
