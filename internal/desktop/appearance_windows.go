//go:build windows

package desktop

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"strconv"
	"strings"
	"syscall"
	"unsafe"

	"github.com/david6ca/modelbridge/assets"
)

const (
	brandPink   uint32 = 0xe94f76
	brandOrange uint32 = 0xff9166
)

type palette struct {
	background, text, muted, panel, border, button, hover, input uint32
	accent, secondary, danger, toggle, on, knob, tile, badge     uint32
	connected, disconnected                                      uint32
}

func colorRef(rgb uint32) uintptr {
	return uintptr(rgb&0xff)<<16 | uintptr(rgb&0xff00) | uintptr(rgb>>16)
}

func themePalette(dark, high bool) palette {
	if high {
		system := func(index uintptr) uint32 {
			ref := uint32(proc("GetSysColor", index))
			return ref&0xff<<16 | ref&0xff00 | ref>>16
		}
		bg, fg, face, accent := system(5), system(8), system(15), system(13)
		return palette{bg, fg, fg, bg, fg, face, face, bg, accent, accent, fg, bg, accent, system(14), face, bg, fg, fg}
	}
	if dark {
		return palette{0x191014, 0xfff0f4, 0xbda2ac, 0x261a20, 0x49303a, 0x302129, 0x402934, 0x20151a,
			0xe94f76, 0xff9166, 0xf85149, 0x8d7179, 0xc9355d, 0xffffff, 0x33222a, 0x2c1520, 0x3fb950, 0x9ca3af}
	}
	return palette{0xfff5f3, 0x3d202a, 0x80616c, 0xfffcfb, 0xf0d8dd, 0xffffff, 0xffe6e5, 0xfff9f7,
		0xb52d52, 0xb94722, 0xdc2626, 0x9c7783, 0xb52d52, 0xffffff, 0xffffff, 0xffe7ed, 0x15803d, 0x6b7280}
}

func (w *Window) loadArtwork() error {
	w.artwork = map[string]image.Image{}
	for name, data := range map[string][]byte{"github": assets.GitHub, "claude": assets.Claude, "codex": assets.Codex, "workbuddy": assets.WorkBuddy, "antigravity": assets.Antigravity} {
		im, err := png.Decode(bytes.NewReader(data))
		if err != nil {
			return fmt.Errorf("load %s artwork: %w", name, err)
		}
		w.artwork[name] = im
	}
	return nil
}

func (w *Window) tokenValue() string {
	buffer := make([]uint16, 8193)
	proc("GetWindowTextW", w.control(idToken), uintptr(unsafe.Pointer(&buffer[0])), uintptr(len(buffer)))
	return strings.TrimSpace(syscall.UTF16ToString(buffer))
}

func (w *Window) usage() (float64, float64, bool) {
	u := object(w.status["usage"])
	used, usedOK := u["creditsUsed"].(float64)
	total, totalOK := u["entitlement"].(float64)
	ok := usedOK && totalOK && u["unlimited"] != true && used >= 0 && total > 0 &&
		!math.IsNaN(used) && !math.IsNaN(total) && !math.IsInf(used, 0) && !math.IsInf(total, 0)
	return used, total, ok
}

func credits(value float64) string {
	parts := strings.SplitN(strconv.FormatFloat(value, 'f', -1, 64), ".", 2)
	for i := len(parts[0]) - 3; i > 0; i -= 3 {
		parts[0] = parts[0][:i] + "," + parts[0][i:]
	}
	return strings.Join(parts, ".")
}

func (w *Window) contentHeight() int {
	switch w.view {
	case "connected":
		return 356
	case "idle", "starting":
		return 259
	case "settings":
		return 236
	case "device":
		return 232
	}
	return windowHeight
}

func (w *Window) layout() {
	dc := proc("GetDC", w.Handle)
	if dc == 0 {
		w.notice = "Windows could not measure the interface text."
		return
	}
	defer proc("ReleaseDC", w.Handle, dc)
	old, _, _ := gdi.NewProc("SelectObject").Call(dc, w.small)
	defer gdi.NewProc("SelectObject").Call(dc, old)
	measure := func(title string) (int, error) {
		var extent point
		if result, _, _ := gdi.NewProc("GetTextExtentPoint32W").Call(dc, uintptr(unsafe.Pointer(wide(title))),
			uintptr(len(syscall.StringToUTF16(title))-1), uintptr(unsafe.Pointer(&extent))); result == 0 {
			return 0, fmt.Errorf("Windows could not measure %q.", title)
		}
		return (int(extent.X)*96 + w.dpi - 1) / w.dpi, nil
	}
	width, err := measure(w.tr("Connected"))
	if err != nil {
		w.notice = err.Error()
		return
	}
	accountWidth := width + 34
	var hint, link *control
	for i := range w.controls {
		switch w.controls[i].id {
		case 3:
			hint = &w.controls[i]
		case idTokenView:
			link = &w.controls[i]
		}
	}
	if hint != nil && link != nil {
		for _, c := range []*control{hint, link} {
			width, err := measure(w.tr(c.title))
			if err != nil {
				w.notice = err.Error()
				return
			}
			c.w = width + 8
		}
		hint.x = (windowWidth - hint.w - 6 - link.w) / 2
		link.x = hint.x + hint.w + 6
		hint.y = link.y
	}
	for i := range w.controls {
		c := &w.controls[i]
		if c.view == "account-popup" {
			continue
		}
		c.y = c.baseY
		if c.id == idAccounts {
			c.x, c.y, c.w, c.h = 340-accountWidth, 20, accountWidth, 32
			if w.view != "connected" {
				c.x, c.y, c.w, c.h = 140, 52, 120, 28
				if w.view == "token" {
					c.y = 60
				}
			}
		} else if c.id == 7 {
			c.w = min(204, 340-accountWidth-8-c.x)
		} else if c.id == idSettings && w.view == "connected" {
			c.y = 20
		} else if c.id == idCancelAccount {
			c.x, c.y, c.w, c.h = 32, 60, 76, 28
			if w.view == "device" {
				c.x, c.y, c.w, c.h = 16, 0, 32, 32
			} else if w.view == "idle" && w.addingAccount {
				c.x, c.y, c.w, c.h = 16, 8, 32, 32
			}
		} else if c.id == idConnect {
			c.y = 100
			if w.view == "token" {
				c.y = 94
			}
		} else if c.id == 12 {
			c.x, c.w = 32, 336
			c.y, c.h = 252, 70
			switch w.view {
			case "starting":
				c.x, c.y, c.w, c.h = 40, 100, 320, 90
			case "idle":
				c.y, c.h = 191, 44
			case "connected":
				c.x, c.y, c.h, c.w = 28, 58, 32, 344
			case "settings":
				c.x, c.y, c.w, c.h = 48, 24, 328, 32
			// case "client", "server":
			// 	c.y, c.h = 280, 42
			case "token":
				c.y, c.h = 267, 62
			case "device":
				c.x, c.y, c.w, c.h = 40, 160, 320, 32
			case "quitting":
				c.y = 160
			}
		}
		proc("MoveWindow", c.handle, uintptr(c.x*w.dpi/96), uintptr(c.y*w.dpi/96), uintptr(c.w*w.dpi/96), uintptr(c.h*w.dpi/96), 0)
		if c.class == "COMBOBOX" {
			var bounds rect
			proc("GetWindowRect", c.handle, uintptr(unsafe.Pointer(&bounds)))
			// Win32 chooses the collapsed height from the font, not the requested row height.
			offset := (c.h*w.dpi/96 - int(bounds.Bottom-bounds.Top)) / 2
			proc("SetWindowPos", c.handle, 0, uintptr(c.x*w.dpi/96), uintptr(c.y*w.dpi/96+offset), 0, 0, 0x15)
		}
	}
}

type paintStruct struct {
	DC              uintptr
	Erase           uint32
	Rect            rect
	Restore, Update uint32
	Reserved        [32]byte
}

type painter struct {
	w  *Window
	dc uintptr
}

func (p painter) s(n int) uintptr { return uintptr(int64(n * p.w.dpi / 96)) }

func (p painter) fill(x, y, width, height int, rgb uint32) {
	brush, _, _ := gdi.NewProc("CreateSolidBrush").Call(colorRef(rgb))
	defer gdi.NewProc("DeleteObject").Call(brush)
	r := rect{int32(p.s(x)), int32(p.s(y)), int32(p.s(x + width)), int32(p.s(y + height))}
	proc("FillRect", p.dc, uintptr(unsafe.Pointer(&r)), brush)
}

func (p painter) round(x, y, width, height, radius int, fill, border uint32) {
	outer, _, _ := gdi.NewProc("CreateSolidBrush").Call(colorRef(border))
	inner, _, _ := gdi.NewProc("CreateSolidBrush").Call(colorRef(fill))
	pen, _, _ := gdi.NewProc("GetStockObject").Call(8)
	oldBrush, _, _ := gdi.NewProc("SelectObject").Call(p.dc, outer)
	oldPen, _, _ := gdi.NewProc("SelectObject").Call(p.dc, pen)
	// Penless GDI RoundRect omits the final pixel row and column.
	left, top, right, bottom := p.s(x), p.s(y), p.s(x+width)+1, p.s(y+height)+1
	stroke := uintptr(max(1, (p.w.dpi+48)/96))
	diameter := p.s(radius * 2)
	gdi.NewProc("RoundRect").Call(p.dc, left, top, right, bottom, diameter, diameter)
	if right > left+2*stroke && bottom > top+2*stroke {
		gdi.NewProc("SelectObject").Call(p.dc, inner)
		insetDiameter := uintptr(max(0, int(diameter)-2*int(stroke)))
		gdi.NewProc("RoundRect").Call(p.dc, left+stroke, top+stroke, right-stroke, bottom-stroke, insetDiameter, insetDiameter)
	}
	gdi.NewProc("SelectObject").Call(p.dc, oldBrush)
	gdi.NewProc("SelectObject").Call(p.dc, oldPen)
	gdi.NewProc("DeleteObject").Call(outer)
	gdi.NewProc("DeleteObject").Call(inner)
}

func (p painter) line(x1, y1, x2, y2, width int, rgb uint32) {
	pen, _, _ := gdi.NewProc("CreatePen").Call(0, p.s(width), colorRef(rgb))
	old, _, _ := gdi.NewProc("SelectObject").Call(p.dc, pen)
	gdi.NewProc("MoveToEx").Call(p.dc, p.s(x1), p.s(y1), 0)
	gdi.NewProc("LineTo").Call(p.dc, p.s(x2), p.s(y2))
	gdi.NewProc("SelectObject").Call(p.dc, old)
	gdi.NewProc("DeleteObject").Call(pen)
}

func (p painter) text(value string, x, y, width, height int, font uintptr, rgb uint32, flags uintptr) {
	gdi.NewProc("SelectObject").Call(p.dc, font)
	gdi.NewProc("SetTextColor").Call(p.dc, colorRef(rgb))
	gdi.NewProc("SetBkMode").Call(p.dc, 1)
	r := rect{int32(p.s(x)), int32(p.s(y)), int32(p.s(x + width)), int32(p.s(y + height))}
	if proc("SendMessageW", p.w.Handle, 0x129, 0, 0)&2 != 0 {
		flags |= 0x100000
	}
	if p.w.locale() == "ar" {
		flags |= 0x20000
	}
	proc("DrawTextW", p.dc, uintptr(unsafe.Pointer(wide(value))), ^uintptr(0), uintptr(unsafe.Pointer(&r)), flags)
}

func (w *Window) gradientColors() (uint32, uint32) {
	if w.highContrast {
		return w.palette.accent, w.palette.secondary
	}
	return brandPink, brandOrange
}

func (p painter) gradient(x, y, width, height int) {
	type vertex struct {
		X, Y                    int32
		Red, Green, Blue, Alpha uint16
	}
	v := func(x, y int, rgb uint32) vertex {
		return vertex{int32(p.s(x)), int32(p.s(y)), uint16(rgb>>16) << 8, uint16(rgb>>8) << 8, uint16(rgb) << 8, 0xff00}
	}
	start, end := p.w.gradientColors()
	vertices := [2]vertex{v(x, y, start), v(x+width, y+height, end)}
	mesh := [2]uint32{0, 1}
	syscall.NewLazyDLL("msimg32.dll").NewProc("GradientFill").Call(p.dc, uintptr(unsafe.Pointer(&vertices[0])), 2, uintptr(unsafe.Pointer(&mesh[0])), 1, 0)
}

func (p painter) gradientText(value string, x, y, width, height int, font uintptr) {
	mem, _, _ := gdi.NewProc("CreateCompatibleDC").Call(p.dc)
	defer gdi.NewProc("DeleteDC").Call(mem)
	header := struct {
		Size                   uint32
		Width, Height          int32
		Planes, Bits           uint16
		Compression, ImageSize uint32
		X, Y                   int32
		Used, Important        uint32
	}{Size: 40, Width: int32(p.s(width)), Height: -int32(p.s(height)), Planes: 1, Bits: 32}
	var pixels uintptr
	bitmap, _, _ := gdi.NewProc("CreateDIBSection").Call(p.dc, uintptr(unsafe.Pointer(&header)), 0, uintptr(unsafe.Pointer(&pixels)), 0, 0)
	if bitmap == 0 || pixels == 0 {
		p.w.notice = "Windows could not render the gradient text."
		p.text(value, x, y, width, height, font, p.w.palette.text, 0x824)
		return
	}
	old, _, _ := gdi.NewProc("SelectObject").Call(mem, bitmap)
	defer func() {
		gdi.NewProc("SelectObject").Call(mem, old)
		gdi.NewProc("DeleteObject").Call(bitmap)
	}()
	mask := painter{p.w, mem}
	mask.fill(0, 0, width, height, 0)
	gdi.NewProc("SelectObject").Call(mem, font)
	extra, _, _ := gdi.NewProc("GetTextCharacterExtra").Call(p.dc)
	gdi.NewProc("SetTextCharacterExtra").Call(mem, extra)
	gdi.NewProc("SetTextColor").Call(mem, 0xffffff)
	gdi.NewProc("SetBkMode").Call(mem, 1)
	gdi.NewProc("TextOutW").Call(mem, 0, 0, uintptr(unsafe.Pointer(wide(value))), uintptr(len(syscall.StringToUTF16(value))-1))
	gdi.NewProc("GdiFlush").Call()
	data := make([]byte, int(header.Width)*int(-header.Height)*4)
	kernel.NewProc("RtlMoveMemory").Call(uintptr(unsafe.Pointer(&data[0])), pixels, uintptr(len(data)))
	bg := p.w.palette.background
	if font == p.w.codeFont {
		bg = p.w.palette.input
	}
	startColor, endColor := p.w.gradientColors()
	for row := 0; row < int(-header.Height); row++ {
		for column := 0; column < int(header.Width); column++ {
			index := (row*int(header.Width) + column) * 4
			alpha := (uint32(data[index]) + uint32(data[index+1]) + uint32(data[index+2])) / 3
			t := float64(column) / float64(header.Width)
			for channel := 0; channel < 3; channel++ {
				shift := uint(channel * 8)
				start, end := (startColor>>shift)&255, (endColor>>shift)&255
				rgb := uint32(float64(start)*(1-t) + float64(end)*t)
				data[index+channel] = byte((rgb*alpha + ((bg>>shift)&255)*(255-alpha)) / 255)
			}
		}
	}
	gdi.NewProc("StretchDIBits").Call(p.dc, p.s(x), p.s(y), p.s(width), p.s(height), 0, 0, uintptr(header.Width), uintptr(-header.Height),
		uintptr(unsafe.Pointer(&data[0])), uintptr(unsafe.Pointer(&header)), 0, 0xcc0020)
}

func (p painter) artwork(name string, x, y, size int, bg, tint uint32, mask bool) {
	im := p.w.artwork[name]
	bounds := im.Bounds()
	data := make([]byte, bounds.Dx()*bounds.Dy()*4)
	for y := 0; y < bounds.Dy(); y++ {
		for x := 0; x < bounds.Dx(); x++ {
			c := color.NRGBAModel.Convert(im.At(bounds.Min.X+x, bounds.Min.Y+y)).(color.NRGBA)
			rgb := uint32(c.R)<<16 | uint32(c.G)<<8 | uint32(c.B)
			if mask {
				rgb = tint
			}
			offset := (y*bounds.Dx() + x) * 4
			for channel := 0; channel < 3; channel++ {
				shift := uint(channel * 8)
				foreground, background := (rgb>>shift)&0xff, (bg>>shift)&0xff
				data[offset+channel] = byte((foreground*uint32(c.A) + background*(255-uint32(c.A))) / 255)
			}
		}
	}
	header := struct {
		Size                   uint32
		Width, Height          int32
		Planes, Bits           uint16
		Compression, ImageSize uint32
		X, Y                   int32
		Used, Important        uint32
	}{Size: 40, Width: int32(bounds.Dx()), Height: -int32(bounds.Dy()), Planes: 1, Bits: 32}
	gdi.NewProc("SetStretchBltMode").Call(p.dc, 4)
	gdi.NewProc("SetBrushOrgEx").Call(p.dc, 0, 0, 0)
	gdi.NewProc("StretchDIBits").Call(p.dc, p.s(x), p.s(y), p.s(size), p.s(size), 0, 0, uintptr(bounds.Dx()), uintptr(bounds.Dy()),
		uintptr(unsafe.Pointer(&data[0])), uintptr(unsafe.Pointer(&header)), 0, 0xcc0020)
}

func (w *Window) glassTint() (b, g, r, a byte) {
	a = 190
	if w.dark {
		a = 170
	}
	c := w.palette.panel
	r = byte(((c >> 16) & 0xff) * uint32(a) / 255)
	g = byte(((c >> 8) & 0xff) * uint32(a) / 255)
	b = byte((c & 0xff) * uint32(a) / 255)
	return b, g, r, a
}

func (w *Window) paintWindow(dc uintptr) {
	var ps paintStruct
	if dc == 0 {
		dc = proc("BeginPaint", w.Handle, uintptr(unsafe.Pointer(&ps)))
		defer proc("EndPaint", w.Handle, uintptr(unsafe.Pointer(&ps)))
	}
	if w.view == "connected" && w.glassBottom() {
		tb, tg, tr, ta := w.glassTint()
		w.bufferedAlpha(dc, windowWidth, w.contentHeight(), func(_ painter, pix []byte, wPx, hPx int) {
			headerPx := min(hPx, 100*w.dpi/96)
			for y := 0; y < hPx; y++ {
				row := y * wPx * 4
				if y < headerPx {
					for x := 0; x < wPx; x++ {
						i := row + x*4
						pix[i], pix[i+1], pix[i+2], pix[i+3] = 0, 0, 0, 255
					}
				} else {
					for x := 0; x < wPx; x++ {
						i := row + x*4
						pix[i], pix[i+1], pix[i+2], pix[i+3] = tb, tg, tr, ta
					}
				}
			}
		})
		return
	}
	w.buffered(dc, windowWidth, w.contentHeight(), func(p painter) {
		c := w.palette
		p.fill(0, 0, windowWidth, w.contentHeight(), c.background)
		switch w.view {
		case "connected":
			header := uint32(0)
			if w.highContrast {
				header = c.background
			}
			p.fill(0, 0, windowWidth, 100, header)
			p.fill(0, 100, windowWidth, w.contentHeight()-100, c.panel)
		case "device":
			p.round(24, 48, 352, 160, 12, c.input, c.border)
		case "token":
			border := c.border
			if proc("GetFocus") == w.control(idToken) {
				border = c.accent
			}
			p.round(60, 163, 280, 40, 10, c.input, border)
		}
	})
}

func (w *Window) buffered(dc uintptr, width, height int, draw func(painter)) {
	if w.glassBottom() {
		w.bufferedAlpha(dc, width, height, func(p painter, pix []byte, _, _ int) {
			draw(p)
			gdi.NewProc("GdiFlush").Call()
			for i := 3; i < len(pix); i += 4 {
				pix[i] = 255
			}
		})
		return
	}
	mem, _, _ := gdi.NewProc("CreateCompatibleDC").Call(dc)
	bitmap, _, _ := gdi.NewProc("CreateCompatibleBitmap").Call(dc, uintptr(width*w.dpi/96), uintptr(height*w.dpi/96))
	old, _, _ := gdi.NewProc("SelectObject").Call(mem, bitmap)
	draw(painter{w, mem})
	gdi.NewProc("BitBlt").Call(dc, 0, 0, uintptr(width*w.dpi/96), uintptr(height*w.dpi/96), mem, 0, 0, 0x80cc0020)
	gdi.NewProc("SelectObject").Call(mem, old)
	gdi.NewProc("DeleteObject").Call(bitmap)
	gdi.NewProc("DeleteDC").Call(mem)
}

func (w *Window) bufferedAlpha(dc uintptr, width, height int, draw func(p painter, pix []byte, wPx, hPx int)) {
	wPx, hPx := max(1, width*w.dpi/96), max(1, height*w.dpi/96)
	mem, _, _ := gdi.NewProc("CreateCompatibleDC").Call(dc)
	defer gdi.NewProc("DeleteDC").Call(mem)
	header := struct {
		Size                   uint32
		Width, Height          int32
		Planes, Bits           uint16
		Compression, ImageSize uint32
		X, Y                   int32
		Used, Important        uint32
	}{Size: 40, Width: int32(wPx), Height: -int32(hPx), Planes: 1, Bits: 32}
	var ptr uintptr
	bitmap, _, _ := gdi.NewProc("CreateDIBSection").Call(dc, uintptr(unsafe.Pointer(&header)), 0, uintptr(unsafe.Pointer(&ptr)), 0, 0)
	if bitmap == 0 || ptr == 0 {
		return
	}
	old, _, _ := gdi.NewProc("SelectObject").Call(mem, bitmap)
	defer func() {
		gdi.NewProc("SelectObject").Call(mem, old)
		gdi.NewProc("DeleteObject").Call(bitmap)
	}()
	pix := unsafe.Slice((*byte)(unsafe.Pointer(ptr)), wPx*hPx*4)
	clear(pix)
	draw(painter{w, mem}, pix, wPx, hPx)
	gdi.NewProc("GdiFlush").Call()
	gdi.NewProc("BitBlt").Call(dc, 0, 0, uintptr(wPx), uintptr(hPx), mem, 0, 0, 0x00cc0020)
}

func (p painter) alphaText(dst []byte, wPx, hPx int, value string, x, y, width, height int, font uintptr, rgb uint32, flags uintptr) {
	tx, ty := int(p.s(x)), int(p.s(y))
	tw, th := max(1, int(p.s(width))), max(1, int(p.s(height)))
	mem, _, _ := gdi.NewProc("CreateCompatibleDC").Call(p.dc)
	defer gdi.NewProc("DeleteDC").Call(mem)
	header := struct {
		Size                   uint32
		Width, Height          int32
		Planes, Bits           uint16
		Compression, ImageSize uint32
		X, Y                   int32
		Used, Important        uint32
	}{Size: 40, Width: int32(tw), Height: -int32(th), Planes: 1, Bits: 32}
	var ptr uintptr
	bitmap, _, _ := gdi.NewProc("CreateDIBSection").Call(p.dc, uintptr(unsafe.Pointer(&header)), 0, uintptr(unsafe.Pointer(&ptr)), 0, 0)
	if bitmap == 0 || ptr == 0 {
		return
	}
	old, _, _ := gdi.NewProc("SelectObject").Call(mem, bitmap)
	defer func() {
		gdi.NewProc("SelectObject").Call(mem, old)
		gdi.NewProc("DeleteObject").Call(bitmap)
	}()
	mask := unsafe.Slice((*byte)(unsafe.Pointer(ptr)), tw*th*4)
	clear(mask)
	gdi.NewProc("SelectObject").Call(mem, font)
	gdi.NewProc("SetTextColor").Call(mem, 0xffffff)
	gdi.NewProc("SetBkMode").Call(mem, 1)
	if proc("SendMessageW", p.w.Handle, 0x129, 0, 0)&2 != 0 {
		flags |= 0x100000
	}
	if p.w.locale() == "ar" {
		flags |= 0x20000
	}
	r := rect{0, 0, int32(tw), int32(th)}
	proc("DrawTextW", mem, uintptr(unsafe.Pointer(wide(value))), ^uintptr(0), uintptr(unsafe.Pointer(&r)), flags)
	gdi.NewProc("GdiFlush").Call()
	fgR, fgG, fgB := (rgb>>16)&0xff, (rgb>>8)&0xff, rgb&0xff
	for row := 0; row < th && ty+row < hPx; row++ {
		if ty+row < 0 {
			continue
		}
		for col := 0; col < tw && tx+col < wPx; col++ {
			if tx+col < 0 {
				continue
			}
			si := (row*tw + col) * 4
			a := (uint32(mask[si]) + uint32(mask[si+1]) + uint32(mask[si+2])) / 3
			if a == 0 {
				continue
			}
			di := ((ty+row)*wPx + (tx + col)) * 4
			inv := 255 - a
			dst[di] = byte((fgB*a + uint32(dst[di])*inv) / 255)
			dst[di+1] = byte((fgG*a + uint32(dst[di+1])*inv) / 255)
			dst[di+2] = byte((fgR*a + uint32(dst[di+2])*inv) / 255)
			dst[di+3] = byte(a + (uint32(dst[di+3])*inv)/255)
		}
	}
}

func bridgeStatusText(id int, on, pending bool) string {
	if pending {
		return "Working..."
	}
	if on {
		return "Active"
	}
	return "Paused"
}

func (w *Window) paintClientRow(c control, dc uintptr) {
	colors := w.palette
	buffer := make([]uint16, proc("GetWindowTextLengthW", c.handle)+1)
	proc("GetWindowTextW", c.handle, uintptr(unsafe.Pointer(&buffer[0])), uintptr(len(buffer)))
	title := syscall.UTF16ToString(buffer)
	fg := colors.text
	if proc("IsWindowEnabled", c.handle) == 0 {
		fg = colors.muted
	}
	on := proc("SendMessageW", c.handle, 0xf0, 0, 0) == 1
	track, knob := colors.toggle, 2
	if on {
		track, knob = colors.on, 22
	}
	drawChrome := func(p painter) {
		p.round(10, 6, 32, 32, 8, colors.tile, colors.border)
		if c.id == idClaude {
			p.artwork("claude", 16, 12, 20, colors.tile, 0xd97757, true)
		} else if c.id == idWorkBuddy {
			p.artwork("workbuddy", 14, 10, 24, colors.tile, colors.text, false)
		} else if c.id == idAntigravity {
			p.artwork("antigravity", 14, 10, 24, colors.tile, colors.text, false)
		} else if c.id == idCopilot {
			p.artwork("github", 16, 12, 20, colors.tile, colors.accent, true)
		} else {
			p.artwork("codex", 14, 10, 24, colors.tile, colors.text, true)
		}
		p.round(c.w-54, 10, 44, 24, 12, track, colors.border)
		p.round(c.w-54+knob, 13, 18, 18, 9, colors.knob, colors.knob)
		if proc("GetFocus") == c.handle && proc("SendMessageW", w.Handle, 0x129, 0, 0)&1 == 0 {
			r := rect{int32(p.s(c.w - 59)), int32(p.s(6)), int32(p.s(c.w - 7)), int32(p.s(38))}
			gdi.NewProc("SetTextColor").Call(p.dc, colorRef(colors.accent))
			gdi.NewProc("SetBkColor").Call(p.dc, colorRef(colors.panel))
			proc("DrawFocusRect", p.dc, uintptr(unsafe.Pointer(&r)))
		}
	}
	if w.glassBottom() {
		const sentinel uint32 = 0x030201
		tb, tg, tr, ta := w.glassTint()
		w.bufferedAlpha(dc, c.w, c.h, func(p painter, pix []byte, wPx, hPx int) {
			p.fill(0, 0, c.w, c.h, sentinel)
			drawChrome(p)
			gdi.NewProc("GdiFlush").Call()
			for i := 0; i < len(pix); i += 4 {
				if pix[i] == 0x01 && pix[i+1] == 0x02 && pix[i+2] == 0x03 {
					pix[i], pix[i+1], pix[i+2], pix[i+3] = tb, tg, tr, ta
				} else {
					pix[i+3] = 255
				}
			}
			p.alphaText(pix, wPx, hPx, title, 54, 0, 180, c.h, w.small, fg, 0x24)
		})
		return
	}
	w.buffered(dc, c.w, c.h, func(p painter) {
		p.fill(0, 0, c.w, c.h, colors.panel)
		drawChrome(p)
		p.text(title, 54, 0, 180, c.h, w.small, fg, 0x24)
	})
}

func (w *Window) paintControl(c control, dc uintptr) {
	if c.id == idClaude || c.id == idCodex || c.id == idCopilot || c.id == idWorkBuddy || c.id == idAntigravity {
		w.paintClientRow(c, dc)
		return
	}
	w.buffered(dc, c.w, c.h, func(p painter) {
		colors := w.palette
		bg := colors.background
		if w.view == "connected" && c.y < 100 && !w.highContrast {
			header := themePalette(true, false)
			colors.text, colors.muted, colors.hover = header.text, header.muted, header.hover
			colors.connected, colors.danger, colors.accent = header.connected, header.danger, header.accent
			bg = 0
		}
		if w.view == "device" && (c.view == "device" || c.id == 12) {
			bg = colors.input
		}
		p.fill(0, 0, c.w, c.h, bg)
		buffer := make([]uint16, proc("GetWindowTextLengthW", c.handle)+1)
		proc("GetWindowTextW", c.handle, uintptr(unsafe.Pointer(&buffer[0])), uintptr(len(buffer)))
		title := syscall.UTF16ToString(buffer)
		fg := colors.text
		if proc("IsWindowEnabled", c.handle) == 0 {
			fg = colors.muted
		}
		switch c.id {
		case 13:
			p.text(title, 0, 0, c.w, c.h, w.font, colors.muted, 0x25)
		case idAccounts:
			if w.view == "connected" {
				if c.hover {
					p.round(0, 0, c.w, c.h, 5, colors.hover, colors.hover)
				}
				p.text(w.tr("Connected"), 2, 0, c.w-28, c.h, w.small, colors.connected, 0x26)
				p.line(c.w-19, 13, c.w-14, 18, 1, colors.muted)
				p.line(c.w-14, 18, c.w-9, 13, 1, colors.muted)
			} else {
				p.text(title, 0, 0, c.w, c.h, w.small, colors.accent, 0x825)
			}
		case 3, 4, 10, 11, 12, 21, 22, 24, 25:
			rgb := colors.muted
			if c.id == 12 && (w.notice != "" || w.refreshError != "") && w.notice != "Working..." && w.view != "quitting" {
				rgb = colors.danger
			}
			font := w.small
			flags := uintptr(0x810)
			if c.id == 3 {
				flags = 0x824
			}
			if c.id == 12 && w.view == "starting" {
				flags = 0x811
			}
			if c.id == 4 {
				font = w.tiny
			}
			p.text(title, 0, 0, c.w, c.h, font, rgb, flags)
		case 5:
			p.text(title, 0, 0, c.w, c.h, w.small, colors.muted, 0x825)
		case 6:
			var extent point
			gdi.NewProc("SelectObject").Call(p.dc, w.codeFont)
			gdi.NewProc("SetTextCharacterExtra").Call(p.dc, p.s(6))
			gdi.NewProc("GetTextExtentPoint32W").Call(p.dc, uintptr(unsafe.Pointer(wide(title))), uintptr(len(syscall.StringToUTF16(title))-1), uintptr(unsafe.Pointer(&extent)))
			x := max(0, (c.w-int(extent.X)*96/w.dpi)/2)
			p.gradientText(title, x, 0, c.w-x, c.h, w.codeFont)
		case 7:
			var extent point
			gdi.NewProc("SelectObject").Call(p.dc, w.small)
			gdi.NewProc("GetTextExtentPoint32W").Call(p.dc, uintptr(unsafe.Pointer(wide(title))), uintptr(len(syscall.StringToUTF16(title))-1), uintptr(unsafe.Pointer(&extent)))
			width := min(c.w, int(extent.X)*96/w.dpi+38)
			// if w.status["authMethod"] != "remote" {
			p.artwork("github", 0, 4, 16, bg, colors.text, true)
			// }
			p.text(title, 24, 0, width-24, c.h, w.heading, colors.text, 0x8824)
		case 8:
			used, total, _ := w.usage()
			p.text(w.tr("AI credits this cycle"), 0, 0, 170, c.h, w.tiny, colors.muted, 0x824)
			p.text(w.credits(used)+" / "+w.credits(total), 170, 0, c.w-170, c.h, w.tiny, fg, 0x826)
		case 9, 20, 23:
			p.text(title, 0, 0, c.w, c.h, w.heading, fg, 0x824)
		case idAppearanceLabel, idLanguageLabel:
			p.text(title, 0, 0, c.w, c.h, w.font, fg, 0x24)
		case idStartup, idTray:
			p.text(title, 8, 4, c.w-48, 24, w.small, fg, 0x24)
			fill, border := colors.button, colors.muted
			checked := proc("SendMessageW", c.handle, 0xf0, 0, 0) == 1
			if checked {
				fill, border = colors.on, colors.on
			}
			x := c.w - 28
			p.round(x, 6, 20, 20, 4, fill, border)
			if checked {
				p.line(x+4, 16, x+8, 20, 2, colors.knob)
				p.line(x+8, 20, x+16, 11, 2, colors.knob)
			}
		case idSettingsBack:
			p.line(19, 9, 12, 16, 2, colors.muted)
			p.line(12, 16, 19, 23, 2, colors.muted)
		case idCancelAccount:
			if w.view == "device" || (w.view == "idle" && w.addingAccount) {
				p.line(19, 9, 12, 16, 2, colors.muted)
				p.line(12, 16, 19, 23, 2, colors.muted)
			} else {
				fill, border := colors.button, colors.border
				if c.hover || proc("SendMessageW", c.handle, 0xf2, 0, 0)&4 != 0 {
					fill, border = colors.hover, colors.accent
				}
				p.round(0, 0, c.w, c.h, min(10, c.h/3), fill, border)
				p.text(title, 2, 0, c.w-4, c.h, w.bold, fg, 0x25)
			}
		case idSettings:
			if c.hover {
				p.round(0, 0, c.w, c.h, 6, colors.hover, colors.hover)
			}
			p.text("\ue713", 0, 0, c.w, c.h, w.symbolFont, colors.muted, 0x825)
		case idTokenView, idBrowser:
			rgb, flags := colors.accent, uintptr(0x825)
			if c.id == idBrowser && w.view == "device" {
				flags = 0x824
			}
			p.text(title, 0, 0, c.w, c.h, w.small, rgb, flags)
		default:
			if c.id >= accountControlBase {
				w.paintAccountControl(p, c)
				break
			}
			fill, border, font := colors.button, colors.border, w.bold
			if c.hover || proc("SendMessageW", c.handle, 0xf2, 0, 0)&4 != 0 {
				fill, border = colors.hover, colors.accent
			}
			if c.id == idConnect || c.id == idLogin || c.id == idDisconnect {
				fill, fg = colors.button, colors.disconnected
				if c.id == idDisconnect {
					fill, fg, font = bg, colors.connected, w.small
				}
				if c.hover || proc("SendMessageW", c.handle, 0xf2, 0, 0)&4 != 0 {
					border = fg
				}
			} else if c.id == idDone {
				fill, fg = colors.on, colors.knob
				if !c.hover && proc("SendMessageW", c.handle, 0xf2, 0, 0)&4 == 0 {
					border = colors.on
				}
			} else if c.id == idCopy {
				font = w.small
			}
			radius := min(10, c.h/3)
			if c.id == idSettings || c.id == idDisconnect || c.id == idDone {
				radius = 8
			} else if c.id == idCopy {
				radius = 6
			}
			p.round(0, 0, c.w, c.h, radius, fill, border)
			if proc("IsWindowEnabled", c.handle) == 0 && c.id != idConnect && c.id != idLogin && c.id != idDisconnect {
				fg = colors.muted
			}
			if c.id == idSettings {
				p.text("\ue713", 0, 0, c.w, c.h, w.symbolFont, colors.muted, 0x825)
			} else if c.id == idConnect {
				p.artwork("github", 23, 12, 18, fill, fg, true)
				p.text(title, 48, 0, c.w-60, c.h, font, fg, 0x24)
			} else if c.id == idCopy {
				p.round(12, 8, 8, 8, 1, fill, colors.muted)
				p.round(15, 5, 8, 8, 1, fill, colors.muted)
				p.text(title, 27, 0, 35, c.h, font, fg, 0x24)
			} else {
				p.text(title, 2, 0, c.w-4, c.h, font, fg, 0x25)
			}
		}
		if c.class == "BUTTON" && proc("GetFocus") == c.handle && proc("SendMessageW", w.Handle, 0x129, 0, 0)&1 == 0 {
			x, y, right, bottom := 2, 2, c.w-2, c.h-2
			if c.id == idStartup || c.id == idTray {
				x, y, right, bottom = c.w-32, 2, c.w-4, 30
			} else if c.id == idClaude || c.id == idCodex || c.id == idCopilot || c.id == idWorkBuddy || c.id == idAntigravity {
				x, y, right, bottom = c.w-59, 6, c.w-7, 38
			}
			r := rect{int32(p.s(x)), int32(p.s(y)), int32(p.s(right)), int32(p.s(bottom))}
			gdi.NewProc("SetTextColor").Call(p.dc, colorRef(colors.accent))
			gdi.NewProc("SetBkColor").Call(p.dc, colorRef(bg))
			proc("DrawFocusRect", p.dc, uintptr(unsafe.Pointer(&r)))
		}
	})
}

var controlCallback = syscall.NewCallback(controlProc)

func controlProc(hwnd uintptr, msg uint32, wp, lp uintptr) uintptr {
	w := active
	if w != nil {
		for i := range w.controls {
			c := &w.controls[i]
			if c.handle != hwnd {
				continue
			}
			if c.class != "EDIT" {
				switch msg {
				case 0xf:
					var ps paintStruct
					dc := proc("BeginPaint", hwnd, uintptr(unsafe.Pointer(&ps)))
					w.paintControl(*c, dc)
					proc("EndPaint", hwnd, uintptr(unsafe.Pointer(&ps)))
					return 0
				case 0x318:
					w.paintControl(*c, wp)
					return 0
				case 0x14:
					return 1
				case 0x200:
					if !c.hover {
						c.hover = true
						track := struct {
							Size, Flags uint32
							Window      uintptr
							Time        uint32
						}{Window: hwnd, Flags: 2}
						track.Size = uint32(unsafe.Sizeof(track))
						proc("TrackMouseEvent", uintptr(unsafe.Pointer(&track)))
						proc("InvalidateRect", hwnd, 0, 0)
						w.redrawAccountRow(c.id)
					}
				case 0x2a3:
					c.hover = false
					proc("InvalidateRect", hwnd, 0, 0)
					w.redrawAccountRow(c.id)
				}
			}
			previous := c.previous
			result := proc("CallWindowProcW", previous, hwnd, uintptr(msg), wp, lp)
			if c.class == "EDIT" && msg == 0x318 && proc("GetWindowTextLengthW", hwnd) == 0 {
				painter{w, wp}.text("Paste your access token", 0, 0, c.w, c.h, w.inputFont, w.palette.muted, 0x824)
			}
			if msg == 7 || msg == 8 || msg == 0xf1 || msg == 0xf3 || msg == 0x128 {
				proc("InvalidateRect", hwnd, 0, 0)
				w.redrawAccountRow(c.id)
				if hwnd == w.control(idToken) {
					proc("InvalidateRect", w.Handle, 0, 0)
				}
			}
			return result
		}
	}
	return proc("DefWindowProcW", hwnd, uintptr(msg), wp, lp)
}
