package dav

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"net"
	"strings"

	"git.mehdix.org/alborz"
	"github.com/emersion/go-webdav"
)

// ObjectError preserves protocol and transport errors, and marks malformed objects unreadable.
func ObjectError(ctx context.Context, path string, err error) error {
	var transport net.Error
	if _, answered := webdav.HTTPErrorCode(err); err != nil && !answered && !errors.As(err, &transport) && ctx.Err() == nil {
		return fmt.Errorf("%w: %s: %v", alborz.ErrUnreadable, path, err)
	}
	return err
}

// ServerMessage is the text a DAV server puts in its error body, which a reader can act on; the XML
// around it is not. An error that is no such body is kept as it is.
func ServerMessage(err error) error {
	s := err.Error()
	i := strings.Index(s, "<error")
	if i < 0 {
		return err
	}
	var body struct {
		Message string `xml:"message"`
	}
	if xml.Unmarshal([]byte(s[i:]), &body) != nil || body.Message == "" {
		return err
	}
	return errors.New(body.Message)
}
