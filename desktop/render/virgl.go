package render

import (
	"image"
	"math"
	"os"
	"unsafe"

	"github.com/adrianliechti/capybara/desktop/canvas"
	"github.com/adrianliechti/capybara/desktop/internal/device"
)

// virgl is the GPU of a virtual machine. It takes the commands of Mesa's virgl
// driver, and the machine below draws them with OpenGL.
type virgl struct {
	card     *os.File
	vertices *picture
	words    []uint32
	object   uint32 // the last number
}

const (
	virglMap      = 0xc0106441 // requests
	virglExecute  = 0xc0406442
	virglParam    = 0xc0106443
	virglCreate   = 0xc0386444
	virglRead     = 0xc02c6446
	virglWrite    = 0xc02c6447
	virglWait     = 0xc0086448
	virglCommands = 128 << 10 // bytes that the kernel takes at once

	virglNew         = 1 // commands
	virglBind        = 2
	virglDestroy     = 3
	virglViewport    = 4
	virglFramebuffer = 5
	virglVertexFrom  = 6
	virglDraw        = 8
	virglInline      = 9
	virglViews       = 10
	virglSamplers    = 18
	virglBindShader  = 31

	virglBlend      = 1 // kinds of objects
	virglRasterizer = 2
	virglDepth      = 3
	virglShader     = 4
	virglElements   = 5
	virglView       = 6
	virglSampler    = 7
	virglSurface    = 8

	virglBGRA   = 1 // formats
	virglBGRX   = 2
	virglFloat2 = 29
	virglFloat4 = 31
	virglByte   = 64

	virglTarget  = 1 << 1 // what a picture is for
	virglTexture = 1 << 3
	virglVertex  = 1 << 4
	virglScanout = 1 << 18
)

// The objects that are always the same.
const (
	virglReplace = 1 + iota
	virglOver
	virglFill
	virglNoDepth
	virglCorner
	virglNearest
	virglLinear
	virglVertexShader
	virglTextureShader
	virglColorShader
	virglFirst // for pictures
)

const (
	virglVertexCode = `VERT
DCL IN[0]
DCL IN[1]
DCL OUT[0], POSITION
DCL OUT[1], GENERIC[0]
  0: MOV OUT[0], IN[0]
  1: MOV OUT[1], IN[1]
  2: END
`
	virglTextureCode = `FRAG
DCL IN[0], GENERIC[0], LINEAR
DCL OUT[0], COLOR
DCL SAMP[0]
DCL SVIEW[0], 2D, FLOAT
DCL TEMP[0]
  0: TEX TEMP[0], IN[0], SAMP[0], 2D
  1: MOV OUT[0], TEMP[0]
  2: END
`
	virglColorCode = `FRAG
DCL IN[0], GENERIC[0], LINEAR
DCL OUT[0], COLOR
  0: MOV OUT[0], IN[0]
  1: END
`
	virglMostVertices = 2048
	virglVertexBytes  = int(unsafe.Sizeof(vertex{}))
)

func newVirgl(card *os.File) (*virgl, error) {
	v := &virgl{card: card, object: virglFirst}
	has := make([]uint32, 1)
	arg := [2]uint64{1, device.Address(has)} // 3D_FEATURES
	if err := device.Call(card, virglParam, unsafe.Pointer(&arg)); err != nil {
		return nil, err
	}
	if has[0] == 0 {
		return nil, os.ErrNotExist
	}
	var err error
	if v.vertices, err = v.resource(0, virglByte, virglVertex, virglMostVertices*virglVertexBytes, 1); err != nil {
		return nil, err
	}
	const one, zero, invert = 1, 0x11, 0x13 // factors, the last of the alpha of the source
	blend := func(name uint32, on, to uint32) {
		target := on | one<<4 | to<<9 | one<<17 | to<<22 | 0xf<<27
		v.put(virglNew, virglBlend, name, 0, 0, target, target, target, target, target, target, target, target)
	}
	blend(virglReplace, 0, zero)
	blend(virglOver, 1, invert)
	f := math.Float32bits
	v.put(virglNew, virglRasterizer, virglFill, 1<<1|1<<29, f(1), 0, 0, f(1), 0, 0, 0)
	v.put(virglNew, virglDepth, virglNoDepth, 0, 0, 0, 0)
	v.put(virglNew, virglElements, virglCorner, 0, 0, 0, virglFloat2, 8, 0, 0, virglFloat4)
	const clamp, noLevels = 2 | 2<<3 | 2<<6, 2 << 11
	v.put(virglNew, virglSampler, virglNearest, clamp|noLevels, 0, 0, 0, 0, 0, 0, 0)
	v.put(virglNew, virglSampler, virglLinear, clamp|noLevels|1<<9|1<<13, 0, 0, 0, 0, 0, 0, 0)
	v.shader(virglVertexShader, 0, virglVertexCode)
	v.shader(virglTextureShader, 1, virglTextureCode)
	v.shader(virglColorShader, 1, virglColorCode)
	return v, v.submit()
}

func (v *virgl) put(command, object uint32, words ...uint32) {
	v.words = append(v.words, command|object<<8|uint32(len(words))<<16)
	v.words = append(v.words, words...)
}

func (v *virgl) shader(name, stage uint32, code string) {
	text := make([]uint32, len(code)/4+1) // and a zero at the end
	copy(unsafe.Slice((*byte)(unsafe.Pointer(&text[0])), 4*len(text)), code)
	const tokens = 300 // more than there are
	v.put(virglNew, virglShader, append([]uint32{name, stage, uint32(len(code) + 1), tokens, 0}, text...)...)
}

// submit has the GPU do the commands. It takes the handles of buffers that
// they use.
func (v *virgl) submit(handles ...uint32) error {
	arg := struct {
		flags, size           uint32
		commands, handles     uint64
		count                 uint32
		fence                 int32
		ring, stride, in, out uint32
		inList, outList       uint64
	}{size: uint32(4 * len(v.words)), commands: device.Address(v.words), handles: device.Address(handles), count: uint32(len(handles))}
	if arg.size > virglCommands {
		v.words = v.words[:0]
		return errTooMuch
	}
	err := device.Call(v.card, virglExecute, unsafe.Pointer(&arg))
	v.words = v.words[:0]
	return err
}

func (v *virgl) resource(target, format, use uint32, w, h int) (*picture, error) {
	pixel := 4
	if format == virglByte {
		pixel = 1
	}
	arg := struct {
		target, format, use, w, h, depth, layers, last, samples, flags, handle, resource, size, stride uint32
	}{target: target, format: format, use: use, w: uint32(w), h: uint32(h), depth: 1, layers: 1, size: uint32(w * h * pixel)}
	if err := device.Call(v.card, virglCreate, unsafe.Pointer(&arg)); err != nil {
		return nil, err
	}
	p := &picture{Buffer: Buffer{v.card, arg.handle, uint32(w * pixel), w, h}, object: arg.resource}
	at := struct {
		offset    uint64
		handle, _ uint32
	}{handle: arg.handle}
	err := device.Call(v.card, virglMap, unsafe.Pointer(&at))
	if err == nil {
		p.data, err = device.Map(v.card, at.offset, int(arg.size))
	}
	if err != nil {
		device.Free(v.card, arg.handle, nil)
		return nil, err
	}
	return p, nil
}

func (v *virgl) create(w, h int, screen bool) (*picture, error) {
	const flat = 2 // a texture with two sides
	var p *picture
	var err error
	if screen {
		p, err = v.resource(flat, virglBGRX, virglTarget|virglTexture|virglScanout, w, h)
	} else {
		p, err = v.resource(flat, virglBGRA, virglTexture, w, h)
	}
	if err != nil {
		return nil, err
	}
	v.object++
	p.view, p.screen = v.object, screen
	if screen {
		v.put(virglNew, virglSurface, p.view, p.object, virglBGRX, 0, 0)
	} else {
		v.put(virglNew, virglView, p.view, p.object, virglBGRA, 0, 0, 0|1<<3|2<<6|3<<9)
	}
	return p, nil // the next frame makes the object
}

func (v *virgl) free(p *picture) {
	kind := uint32(virglView)
	if p.screen {
		kind = virglSurface
	}
	v.put(virglDestroy, kind, p.view)
	v.submit(p.Handle)
	device.Free(v.card, p.Handle, p.data)
}

func (v *virgl) wait(p *picture) error {
	arg := [2]uint32{p.Handle}
	return device.Call(v.card, virglWait, unsafe.Pointer(&arg))
}

// transfer copies between the memory of the program and of the GPU.
func (v *virgl) transfer(p *picture, request uintptr, r image.Rectangle) error {
	arg := [11]uint32{p.Handle, uint32(r.Min.X), uint32(r.Min.Y), 0, uint32(r.Dx()), uint32(r.Dy()), 1, 0, uint32(r.Min.Y)*p.Pitch + uint32(4*r.Min.X), p.Pitch, 0}
	return device.Call(v.card, request, unsafe.Pointer(&arg))
}

func (v *virgl) load(p *picture, from *canvas.Image, changed []image.Rectangle) error {
	if err := v.wait(p); err != nil {
		return err
	}
	for _, r := range changed {
		for y := r.Min.Y; y < r.Max.Y; y++ {
			copy(p.row(y, r), from.Row(y, r.Min.X, r.Max.X))
		}
		if err := v.transfer(p, virglWrite, r); err != nil {
			return err
		}
	}
	return nil
}

func (v *virgl) read(p *picture, to *canvas.Image, changed []image.Rectangle) error {
	for _, r := range changed {
		if err := v.transfer(p, virglRead, r); err != nil {
			return err
		}
	}
	if err := v.wait(p); err != nil {
		return err
	}
	for _, r := range changed {
		for y := r.Min.Y; y < r.Max.Y; y++ {
			row := to.Row(y, r.Min.X, r.Max.X)
			copy(row, p.row(y, r))
			for i := range row {
				row[i] |= 0xff << 24
			}
		}
	}
	return nil
}

// row returns pixels in the memory of a picture without tiles.
func (p *picture) row(y int, r image.Rectangle) []uint32 {
	return unsafe.Slice((*uint32)(unsafe.Pointer(&p.data[y*int(p.Pitch)+4*r.Min.X])), r.Dx())
}

func (v *virgl) draw(to *picture, _ []image.Rectangle, batches []batch, vertices []vertex) error {
	if len(vertices) > virglMostVertices {
		return errTooMuch
	}
	if len(vertices) == 0 {
		return nil
	}
	f := math.Float32bits
	w, h := float32(to.W), float32(to.H)
	// Pixels become -1 to 1 for the GPU, and the viewport makes them pixels
	// again.
	list := make([]uint32, 0, 11+len(vertices)*virglVertexBytes/4)
	size := uint32(len(vertices) * virglVertexBytes)
	list = append(list, v.vertices.object, 0, 0, 0, 0, 0, 0, 0, size, 1, 1)
	for _, c := range vertices {
		list = append(list, f(c.X*2/w-1), f(c.Y*2/h-1), f(c.A), f(c.B), f(c.C), f(c.D))
	}
	v.put(virglInline, 0, list...)
	v.put(virglFramebuffer, 0, 1, 0, to.view)
	v.put(virglViewport, 0, 0, f(w/2), f(h/2), f(0.5), f(w/2), f(h/2), f(0.5))
	v.put(virglBind, virglRasterizer, virglFill)
	v.put(virglBind, virglDepth, virglNoDepth)
	v.put(virglBind, virglElements, virglCorner)
	v.put(virglVertexFrom, 0, uint32(virglVertexBytes), 0, v.vertices.object)
	v.put(virglBindShader, 0, virglVertexShader, 0)
	handles := []uint32{to.Handle, v.vertices.Handle}
	first := 0
	for _, b := range batches {
		blend, shader, sampler := uint32(virglReplace), uint32(virglColorShader), uint32(virglNearest)
		if b.blend {
			blend = virglOver
		}
		if b.texture != nil {
			shader = virglTextureShader
			if b.smooth {
				sampler = virglLinear
			}
			v.put(virglViews, 0, 1, 0, b.texture.view)
			v.put(virglSamplers, 0, 1, 0, sampler)
			handles = append(handles, b.texture.Handle)
		}
		v.put(virglBind, virglBlend, blend)
		v.put(virglBindShader, 0, shader, 1)
		const triangles = 4
		v.put(virglDraw, 0, uint32(first), uint32(b.count), triangles, 0, 1, 0, 0, 0, 0, 0, math.MaxUint32, 0)
		first += b.count
	}
	return v.submit(handles[:min(len(handles), 128)]...)
}
