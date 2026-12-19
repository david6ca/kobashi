package bridge

import (
	"context"
	"crypto/sha256"
	"log"
	"sort"
	"strings"
)

const (
	codexHistoryBudget = 20_000_000
	codexPayloadBudget = 30_000_000
	codexCurrentTarget = 28_000_000
)

type codexImage struct {
	part     object
	original string
}

type codexImages struct {
	history []codexImage
	current []codexImage
}

type codexPayload struct {
	cache   *pngPayloadOptimizer
	images  codexImages
	size    int
	changed int
	retried bool
}

func (p *codexPayload) prepare(request object, size int) bool {
	p.size = size
	p.images = codexImages{}
	if p.retried || size <= codexHistoryBudget {
		return false
	}
	p.images = collectCodexImages(request)
	p.changed = p.images.shrink(p.cache, size, false)
	return p.changed > 0
}

// Compatibility repairs clone the request. Rebuild their image budget from
// lossless sources rather than re-encoding JPEGs from the previous attempt.
func (p *codexPayload) restore() {
	for _, image := range p.images.history {
		image.part["image_url"] = image.original
	}
	for _, image := range p.images.current {
		image.part["image_url"] = image.original
	}
}

func (p *codexPayload) record(ctx context.Context, size int) {
	log.Printf("request=%s client=Codex image_compress images=%d before_bytes=%d after_bytes=%d", requestLogID(ctx), p.changed, p.size, size)
	p.size = size
}

func (p *codexPayload) retry(request object) bool {
	if p.retried {
		return false
	}
	if p.images.history == nil && p.images.current == nil {
		p.images = collectCodexImages(request)
	}
	p.changed = p.images.shrink(p.cache, p.size, true)
	p.retried = p.changed > 0
	return p.retried
}

func collectCodexImages(request object) codexImages {
	var images codexImages
	input := arr(request["input"])
	turnStart := 0
	for i := len(input) - 1; i >= 0; i-- {
		entry := obj(input[i])
		if entry["role"] == "user" && (entry["type"] == nil || entry["type"] == "message") {
			turnStart = i
			break
		}
	}
	for i, item := range input {
		for _, part := range responseContentParts(obj(item)) {
			image := obj(part)
			url := str(image["image_url"])
			if image["type"] != "input_image" || len(url) < 32<<10 {
				continue
			}
			if !strings.HasPrefix(url, pngDataPrefix) && !strings.HasPrefix(url, "data:image/jpeg;base64,") {
				continue
			}
			if i < turnStart {
				images.history = append(images.history, codexImage{image, url})
			} else {
				images.current = append(images.current, codexImage{image, url})
			}
		}
	}
	sort.SliceStable(images.current, func(i, j int) bool {
		return len(images.current[i].original) > len(images.current[j].original)
	})
	return images
}

func (c *pngPayloadOptimizer) jpegURL(original string, tier imageCompressTier) string {
	key := imageCacheKey{hash: sha256.Sum256([]byte(original)), tier: tier}
	if cached, ok := c.cached(key); ok {
		return cached
	}
	next := compressImageDataURL(original, tier.maxDim, tier.quality)
	if next == original {
		next = ""
	}
	c.remember(key, next)
	return next
}

// Base64 URLs need no JSON escaping. Track their byte deltas instead of
// serializing the entire conversation after every image.
func (images codexImages) shrink(cache *pngPayloadOptimizer, size int, retry bool) int {
	changed := 0
	compress := func(items []codexImage, tier imageCompressTier, target int) {
		for _, image := range items {
			if size <= target {
				break
			}
			previous := str(image.part["image_url"])
			next := cache.jpegURL(image.original, tier)
			if next != "" && len(next) < len(previous) {
				image.part["image_url"] = next
				size -= len(previous) - len(next)
				if retry || previous == image.original {
					changed++
				}
			}
		}
	}
	if retry {
		compress(images.history, imageCompressTier{800, 65}, 0)
		if changed == 0 || size > codexPayloadBudget {
			compress(images.current, imageCompressTier{1280, 75}, 0)
		}
	} else if size > codexPayloadBudget {
		compress(images.history, imageCompressTier{1024, 75}, 0)
		if size > codexPayloadBudget {
			compress(images.history, imageCompressTier{800, 65}, 0)
		}
		if size > codexPayloadBudget {
			compress(images.current, imageCompressTier{1600, 85}, codexCurrentTarget)
		}
	} else if size > codexHistoryBudget {
		compress(images.history, imageCompressTier{1280, 80}, codexHistoryBudget)
	}
	return changed
}
