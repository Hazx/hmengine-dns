// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package platform

import (
	"bytes"
	"errors"
	"io"
)

type verifiedBody struct {
	*bytes.Reader
	raw []byte
}

func (b *verifiedBody) Close() error    { return nil }
func verified(raw []byte) io.ReadCloser { return &verifiedBody{bytes.NewReader(raw), raw} }

// VerifiedBody 返回只读正文，长度上限包含真实字节数。调用方仍需关闭响应。
func VerifiedBody(r io.ReadCloser, limit int64) ([]byte, error) {
	if body, ok := r.(*verifiedBody); ok && body.Len() == len(body.raw) {
		if int64(body.Len()) > limit {
			return nil, errors.New("内部消息超过接口容量")
		}
		_, _ = body.Seek(0, io.SeekEnd)
		return body.raw, nil
	}
	return readBounded(r, limit)
}
