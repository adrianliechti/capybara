package render

import (
	"image"
	"os"
	"testing"

	"github.com/adrianliechti/capybara/desktop/canvas"
)

// TestGPU compares what the GPU of this machine draws with the software.
func TestGPU(t *testing.T) {
	if _, err := os.Stat("/dev/dri/renderD128"); err != nil {
		t.Skip("no GPU: ", err)
	}
	g, err := OpenGPU(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	t.Log("driver ", g.Name())
	compare(t, g)
}

func compare(t *testing.T, r Renderer) {
	const w, h = 500, 300
	software := &Software{}
	for _, r := range []Renderer{software, r} {
		if err := r.Resize(w, h); err != nil {
			t.Fatal(err)
		}
	}
	texture := func(w, h int, opaque bool, f func(x, y int) canvas.Color) *Texture {
		x := NewTexture(w, h)
		x.Opaque = opaque
		for y := range h {
			for i := range w {
				x.Image.Row(y, i, i+1)[0] = uint32(f(i, y))
			}
		}
		return x
	}
	back := texture(w, h, true, func(x, y int) canvas.Color { return canvas.RGB(uint32(x/2<<16 | y/2<<8 | 0x40)) })
	window := texture(161, 93, true, func(x, y int) canvas.Color {
		if (x/7+y/5)%2 == 0 {
			return canvas.RGB(0xf5f4ed)
		}
		return canvas.RGB(uint32(x<<8 | y))
	})
	glass := texture(70, 70, false, func(x, y int) canvas.Color { return canvas.RGB(0xffcc25).Alpha(uint8(3 * x)) })
	smooth := texture(20, 20, true, func(x, y int) canvas.Color { return canvas.RGB(uint32(12*x<<16 | 12*y)) })
	var damage Damage
	scene := []Quad{Plain(back, image.Point{})}
	step := func(name string) {
		t.Helper()
		software.Pixels()
		changed := damage.Next(scene, image.Rect(0, 0, w, h))
		if err := r.Draw(scene, changed); err != nil {
			t.Fatal(name, ": ", err)
		}
		software.Draw(scene, changed)
		got, want := r.Pixels(), software.Pixels()
		wrong := 0
		for y := range h {
			for x := range w {
				a, b := got.Row(y, x, x+1)[0], want.Row(y, x, x+1)[0]
				if far(a, b) {
					if wrong++; wrong <= 3 {
						t.Errorf("%s: %d,%d is %#x, not %#x", name, x, y, a, b)
					}
				}
			}
		}
		if wrong > 3 {
			t.Fatalf("%s: %d wrong pixels", name, wrong)
		}
	}
	step("background")
	scene = append(scene, Plain(window, image.Pt(31, 47)))
	step("window")
	scene = append(scene, Plain(glass, image.Pt(150, 100)), Quad{Color: canvas.RGB(0x23262b), At: image.Rect(0, 280, w, h)},
		Quad{Color: canvas.RGB(0xffffff).Alpha(90), At: image.Rect(10, 10, 60, 290)})
	step("transparent")
	scene = append(scene, Quad{Texture: window, SX: 14, SY: 10, SW: 40, SH: 30, At: image.Rect(300, 20, 340, 50)})
	step("part")
	scene = append(scene, Quad{Texture: smooth, SW: 20, SH: 20, At: image.Rect(350, 60, 450, 160)})
	step("scaled")
	window.Image.Fill(image.Rect(5, 6, 25, 16), canvas.RGB(0xff0000))
	window.Changed(image.Rect(5, 6, 25, 16))
	step("changed texture")
	scene[1].At = scene[1].At.Add(image.Pt(17, -30))
	step("moved")
	scene = scene[:3]
	for range 12 { // the GPU forgets textures
		glass.Changed(image.Rect(0, 0, 1, 1))
		step("fewer")
	}
	scene = append(scene, Quad{Texture: smooth, SW: 20, SH: 20, At: image.Rect(350, 60, 450, 160)})
	step("back again")
}

// far allows for GPUs that round in their own way.
func far(a, b uint32) bool {
	for i := 0; i < 32; i += 8 {
		if d := int(a>>i&255) - int(b>>i&255); d < -2 || d > 2 {
			return true
		}
	}
	return false
}
