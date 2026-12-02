package bridge

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	"image/color"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"sort"
	"strings"
	"unicode/utf8"
)

// GitHub Copilot's /chat/completions endpoint rejects HTTP bodies above ~4-5 MiB
// with HTTP 413. Keep a comfortable margin below that ceiling.
const chatCompletionsPayloadBudget = 3_500_000

type imageCompressTier struct {
	maxDim  int
	quality int
}

var chatImageCompressTiers = []imageCompressTier{
	{maxDim: 1600, quality: 82},
	{maxDim: 1024, quality: 70},
	{maxDim: 768, quality: 55},
}

// fitChatCompletionsPayload progressively downscales and JPEG-compresses
// declared image_url data URIs in messages when a /chat/completions payload
// exceeds budget. Small payloads are returned unchanged.
func fitChatCompletionsPayload(request object, body []byte, budget int) (next []byte, images, maxDim, quality int) {
	if request == nil || len(body) <= budget || len(arr(request["messages"])) == 0 {
		return body, 0, 0, 0
	}
	current := body
	totalChanged := 0
	for _, tier := range chatImageCompressTiers {
		changed := compressChatMessageImages(request, tier.maxDim, tier.quality)
		if changed == 0 {
			continue
		}
		candidate := jsonBytesRaw(request)
		if len(candidate) > 0 && len(candidate) < len(current) {
			current = candidate
			totalChanged += changed
			maxDim = tier.maxDim
			quality = tier.quality
			if len(current) <= budget {
				break
			}
		}
	}
	return current, totalChanged, maxDim, quality
}

// shrinkChatCompletionsFor413 attempts progressive payload reduction after an
// upstream HTTP 413 on /chat/completions. It returns the reduced body, strategy
// name, number of modified items, next stage cursor, and whether reduction
// succeeded.
func shrinkChatCompletionsFor413(request object, body []byte, stage int) (next []byte, strategy string, items int, nextStage int, ok bool) {
	if request == nil || len(arr(request["messages"])) == 0 {
		return nil, "", 0, stage, false
	}
	for s := stage; s < 4; s++ {
		switch s {
		case 0:
			changed := compressChatMessageImages(request, 768, 55)
			if changed > 0 {
				candidate := jsonBytesRaw(request)
				if len(candidate) > 0 && len(candidate) < len(body) {
					return candidate, "compress_images", changed, s + 1, true
				}
			}
		case 1:
			omitted := omitChatMessageImages(request, true)
			if omitted > 0 {
				candidate := jsonBytesRaw(request)
				if len(candidate) > 0 && len(candidate) < len(body) {
					return candidate, "omit_older_images", omitted, s + 1, true
				}
			}
		case 2:
			omitted := omitChatMessageImages(request, false)
			if omitted > 0 {
				candidate := jsonBytesRaw(request)
				if len(candidate) > 0 && len(candidate) < len(body) {
					return candidate, "omit_all_images", omitted, s + 1, true
				}
			}
		case 3:
			if len(body) <= 1<<20 {
				continue
			}
			target := min(chatCompletionsPayloadBudget, len(body)*60/100)
			if target < 512<<10 {
				target = 512 << 10
			}
			truncated := truncateOversizedToolOutputs(request, len(body)-target)
			if truncated > 0 {
				candidate := jsonBytesRaw(request)
				if len(candidate) > 0 && len(candidate) < len(body) {
					return candidate, "truncate_tool_outputs", truncated, s + 1, true
				}
			}
		}
	}
	return nil, "", 0, 4, false
}

func compressChatMessageImages(request object, maxDim, quality int) int {
	changed := 0
	for _, item := range arr(request["messages"]) {
		msg := obj(item)
		if msg == nil {
			continue
		}
		for _, part := range arr(msg["content"]) {
			p := obj(part)
			if p == nil || str(p["type"]) != "image_url" {
				continue
			}
			if urlObj := obj(p["image_url"]); urlObj != nil {
				original := str(urlObj["url"])
				if compressed := compressImageDataURL(original, maxDim, quality); compressed != original {
					urlObj["url"] = compressed
					changed++
				}
			} else if original := str(p["image_url"]); original != "" {
				if compressed := compressImageDataURL(original, maxDim, quality); compressed != original {
					p["image_url"] = compressed
					changed++
				}
			}
		}
	}
	return changed
}

// omitChatMessageImages replaces data:image/... image_url parts with short text
// placeholders. When keepLastMessage is true, images in the last message that
// contains any data-URI image are preserved (only older turns are stripped).
func omitChatMessageImages(request object, keepLastMessage bool) int {
	msgs := arr(request["messages"])
	lastImageMsg := -1
	if keepLastMessage {
		for i, item := range msgs {
			msg := obj(item)
			if msg == nil {
				continue
			}
			for _, part := range arr(msg["content"]) {
				if isImageDataURLPart(obj(part)) {
					lastImageMsg = i
					break
				}
			}
		}
	}
	omitted := 0
	for i, item := range msgs {
		if keepLastMessage && i == lastImageMsg {
			continue
		}
		msg := obj(item)
		if msg == nil {
			continue
		}
		parts := arr(msg["content"])
		if len(parts) == 0 {
			continue
		}
		modified := false
		for j, part := range parts {
			if !isImageDataURLPart(obj(part)) {
				continue
			}
			placeholder := "[Image omitted to stay within request size limit]"
			if keepLastMessage {
				placeholder = "[Earlier image omitted to stay within request size limit]"
			}
			parts[j] = object{"type": "text", "text": placeholder}
			omitted++
			modified = true
		}
		if modified {
			msg["content"] = parts
		}
	}
	return omitted
}

func isImageDataURLPart(p object) bool {
	if p == nil || str(p["type"]) != "image_url" {
		return false
	}
	var rawURL string
	if urlObj := obj(p["image_url"]); urlObj != nil {
		rawURL = str(urlObj["url"])
	} else {
		rawURL = str(p["image_url"])
	}
	return isImageDataURL(rawURL)
}

func isImageDataURL(raw string) bool {
	lower := strings.ToLower(raw)
	if !strings.HasPrefix(lower, "data:image/") {
		return false
	}
	idx := strings.Index(lower, ";base64,")
	return idx > len("data:image/")
}

func compressImageDataURL(original string, maxDim, quality int) string {
	if len(original) < 32<<10 || !isImageDataURL(original) {
		return original
	}
	comma := strings.IndexByte(original, ',')
	if comma < 0 || comma+1 >= len(original) {
		return original
	}
	raw, err := base64.StdEncoding.DecodeString(original[comma+1:])
	if err != nil || len(raw) == 0 {
		return original
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
		return original
	}
	// Guard against decompression bombs.
	if int64(cfg.Width)*int64(cfg.Height) > 64<<20 {
		return original
	}
	img, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return original
	}
	scaled := downscaleToOpaqueRGBA(img, maxDim)
	var out bytes.Buffer
	if err := jpeg.Encode(&out, scaled, &jpeg.Options{Quality: quality}); err != nil {
		return original
	}
	candidate := "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(out.Bytes())
	if len(candidate) >= len(original) {
		return original
	}
	return candidate
}

// downscaleToOpaqueRGBA scales img so its longest side is at most maxDim using
// bilinear interpolation and composites alpha onto white for clean JPEG output.
func downscaleToOpaqueRGBA(src image.Image, maxDim int) *image.RGBA {
	bounds := src.Bounds()
	sw, sh := bounds.Dx(), bounds.Dy()
	tw, th := sw, sh
	if maxDim > 0 && (sw > maxDim || sh > maxDim) {
		if sw >= sh {
			tw = maxDim
			th = max(1, (sh*maxDim+sw/2)/sw)
		} else {
			th = maxDim
			tw = max(1, (sw*maxDim+sh/2)/sh)
		}
	}
	dst := image.NewRGBA(image.Rect(0, 0, tw, th))
	if tw == sw && th == sh {
		for y := 0; y < th; y++ {
			for x := 0; x < tw; x++ {
				dst.SetRGBA(x, y, compositeOnWhite(src.At(bounds.Min.X+x, bounds.Min.Y+y)))
			}
		}
		return dst
	}
	xScale := float64(sw) / float64(tw)
	yScale := float64(sh) / float64(th)
	for y := 0; y < th; y++ {
		fy := (float64(y)+0.5)*yScale - 0.5
		if fy < 0 {
			fy = 0
		}
		y0 := int(fy)
		y1 := min(y0+1, sh-1)
		wy := fy - float64(y0)
		for x := 0; x < tw; x++ {
			fx := (float64(x)+0.5)*xScale - 0.5
			if fx < 0 {
				fx = 0
			}
			x0 := int(fx)
			x1 := min(x0+1, sw-1)
			wx := fx - float64(x0)

			c00 := compositeOnWhite(src.At(bounds.Min.X+x0, bounds.Min.Y+y0))
			c10 := compositeOnWhite(src.At(bounds.Min.X+x1, bounds.Min.Y+y0))
			c01 := compositeOnWhite(src.At(bounds.Min.X+x0, bounds.Min.Y+y1))
			c11 := compositeOnWhite(src.At(bounds.Min.X+x1, bounds.Min.Y+y1))

			r := lerp2D(float64(c00.R), float64(c10.R), float64(c01.R), float64(c11.R), wx, wy)
			g := lerp2D(float64(c00.G), float64(c10.G), float64(c01.G), float64(c11.G), wx, wy)
			b := lerp2D(float64(c00.B), float64(c10.B), float64(c01.B), float64(c11.B), wx, wy)
			dst.SetRGBA(x, y, color.RGBA{R: clampUint8(r), G: clampUint8(g), B: clampUint8(b), A: 255})
		}
	}
	return dst
}

func compositeOnWhite(c color.Color) color.RGBA {
	r, g, b, a := c.RGBA()
	if a == 0xffff {
		return color.RGBA{R: uint8(r >> 8), G: uint8(g >> 8), B: uint8(b >> 8), A: 255}
	}
	// RGBA() returns alpha-premultiplied 16-bit values; add (1 - alpha) * white.
	inv := 0xffff - a
	return color.RGBA{
		R: uint8((r + inv) >> 8),
		G: uint8((g + inv) >> 8),
		B: uint8((b + inv) >> 8),
		A: 255,
	}
}

func lerp2D(v00, v10, v01, v11, wx, wy float64) float64 {
	top := v00*(1-wx) + v10*wx
	bot := v01*(1-wx) + v11*wx
	return top*(1-wy) + bot*wy
}

func clampUint8(v float64) uint8 {
	if v <= 0 {
		return 0
	}
	if v >= 255 {
		return 255
	}
	return uint8(v + 0.5)
}

func truncateOversizedToolOutputs(request object, bytesToShed int) int {
	if bytesToShed <= 0 {
		return 0
	}
	const minKeep = 16 << 10
	type toolEntry struct {
		msg    object
		length int
	}
	var entries []toolEntry
	for _, item := range arr(request["messages"]) {
		msg := obj(item)
		if msg == nil || str(msg["role"]) != "tool" {
			continue
		}
		if s, ok := msg["content"].(string); ok && len(s) > minKeep {
			entries = append(entries, toolEntry{msg: msg, length: len(s)})
		}
	}
	if len(entries) == 0 {
		return 0
	}
	// Trim largest tool outputs first so small outputs stay intact.
	sort.Slice(entries, func(i, j int) bool { return entries[i].length > entries[j].length })
	shed := 0
	truncated := 0
	for _, entry := range entries {
		if shed >= bytesToShed {
			break
		}
		s := str(entry.msg["content"])
		reducible := len(s) - minKeep
		if reducible <= 0 {
			continue
		}
		cut := min(reducible, bytesToShed-shed)
		keep := len(s) - cut
		headLen := keep * 2 / 3
		tailLen := keep - headLen
		head := trimUTF8End(s[:headLen])
		tail := trimUTF8Start(s[len(s)-tailLen:])
		omitted := len(s) - len(head) - len(tail)
		if omitted <= 128 {
			continue
		}
		replacement := fmt.Sprintf("%s\n[... %d bytes truncated to fit upstream request size limit ...]\n%s", head, omitted, tail)
		if len(replacement) >= len(s) {
			continue
		}
		entry.msg["content"] = replacement
		shed += len(s) - len(replacement)
		truncated++
	}
	return truncated
}

func trimUTF8End(s string) string {
	for len(s) > 0 && !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}

func trimUTF8Start(s string) string {
	for len(s) > 0 && !utf8.ValidString(s) {
		s = s[1:]
	}
	return s
}
