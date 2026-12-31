// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import "errors"

// 预览、提交都用同一份输入与时间基准。永久项没有可延长的截止日期。
type expiryImpact struct {
	Extended    int `json:"extended"`
	Shortened   int `json:"shortened"`
	ToTemporary int `json:"to_temporary"`
	ToPermanent int `json:"to_permanent"`
	Unchanged   int `json:"unchanged"`
}

func (p *expiryImpact) adjust(prior, extension, anchor, now int64, absolute *int64) (int64, error) {
	var next int64
	switch {
	case extension > 0 && absolute == nil:
		if extension > 3650*daySeconds || anchor <= 0 || anchor < now-3600 || anchor > now+30 {
			return 0, errors.New("延长时长或基准时间无效，请重新预览")
		}
		if prior != 0 {
			start := max(prior, anchor)
			if start > 253402300799-extension {
				return 0, errors.New("延长后的日期超出支持范围")
			}
			next = start + extension
		}
	case extension == 0 && anchor == 0 && absolute != nil:
		next = *absolute
	default:
		return 0, errors.New("请分别选择延长、设置到期时间或永久有效")
	}
	if next != 0 && (next <= now || next > 253402300799) {
		return 0, errors.New("请指定未来的到期时间或永久有效")
	}
	switch {
	case prior == next:
		p.Unchanged++
	case prior == 0:
		p.ToTemporary++
	case next == 0:
		p.ToPermanent++
	case next > prior:
		p.Extended++
	default:
		p.Shortened++
	}
	return next, nil
}
