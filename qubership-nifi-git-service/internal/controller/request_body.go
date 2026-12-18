package controller

import (
	"strings"

	"github.com/gofiber/fiber/v2"
	"github.com/valyala/fasthttp"
)

// readBoundedBody applies the limit to both the transmitted and decoded body.
func readBoundedBody(c *fiber.Ctx, maxSize int) ([]byte, error) {
	raw := c.BodyRaw()
	if len(raw) > maxSize {
		return nil, fasthttp.ErrBodyTooLarge
	}
	encoding := strings.TrimSpace(c.Get(fiber.HeaderContentEncoding))
	if encoding == "" || strings.EqualFold(encoding, "identity") {
		return raw, nil
	}
	body, err := c.Request().BodyUncompressedWithLimit(maxSize)
	if err != nil {
		return nil, err
	}
	if len(body) > maxSize {
		return nil, fasthttp.ErrBodyTooLarge
	}
	return body, nil
}
