package rpc

import (
	"fmt"
	"net/http"

	"github.com/light-speak/luxo/internal/rpcmask"
	luxerrors "github.com/light-speak/luxo/pkg/lux/errors"
)

// CompactBatchFieldMask prepares a field mask for a generated internal
// svc:batchLoad or svc:load call. Ordinary masks are returned unchanged. The
// compact representation requires a same-version LRPC peer with batch-mask
// support, and only replaces the mask bytes within the existing v5 frame.
func CompactBatchFieldMask(mask []byte) ([]byte, error) {
	if len(mask) <= rpcmask.WireLimit {
		return mask, nil
	}
	return compactBatchFieldMask(mask)
}

func compactBatchFieldMask(mask []byte) ([]byte, error) {
	encoded, err := rpcmask.Encode(mask)
	if err != nil {
		message := fmt.Sprintf("field mask size %d exceeds limit %d", len(mask), rpcmask.WireLimit)
		return nil, luxerrors.New("BadRequest", http.StatusBadRequest, message)
	}
	return encoded, nil
}
