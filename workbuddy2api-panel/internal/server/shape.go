// shape.go 大请求体图片整形（吸收上游 2.3.x 的 shape.ts）。
//
// 为什么需要：客户端每一轮都把整段对话连同所有 base64 图片重发一遍。图片按
// token 计很小，永远不会触发上下文压缩，但字节数只涨不跌，迟早撞上上游请求体
// 上限（413），该会话此后每轮必失败，只能开新会话。
//
// 只动 messages[].content[] 里有 image_url 的节点，其余字段原样转发：
//  1. 同一张图按内容去重，只留最新一份；
//  2. 只保留最新 N 张；
//  3. 仍超字节预算就从最旧的图开始换成文字占位；
//  4. 丢光所有图仍超预算 → overBudget，由调用方回 413。
//
// 不做重编码（上游用 ffmpeg 缩图）：本仓不引入外部可执行依赖；去重/限量/丢最旧
// 已能止住「只涨不跌」，单图过大由预算截断兜住。
// 默认关闭：Config.Shape.MaxBytes <= 0 时 body 原样返回（零分配）。
package server

import (
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
)

// ShapeOptions 整形参数。零值 = 关闭，请求体一个字节不动。
type ShapeOptions struct {
	// MaxBytes 整形后的请求体预算；超过就继续丢最旧的图。<=0 关闭整形。
	MaxBytes int64
	// MaxImages 保留最新的 N 张图（<=0 用 defaultShapeMaxImages）。
	MaxImages int
}

const defaultShapeMaxImages = 64

// shapeImagePlaceholder 被预算丢掉的图留下的文字占位。保留「这里曾经有图」的
// 事实，模型不会把缺失的图当成用户没发过。
const shapeImagePlaceholder = `{"type":"text","text":"[image omitted by gateway: request body over byte budget]"}`

// shapeEmptyContentPlaceholder 一张消息里的图全被丢光时的内容占位（空 content
// 数组会被上游判 11151 empty content）。
const shapeEmptyContentPlaceholder = `{"type":"text","text":"[image omitted by gateway]"}`

func (o ShapeOptions) enabled() bool { return o.MaxBytes > 0 }

// ShapeOptionsFromEnv 从 WB2A_SHAPE_* 读整形参数，只在启动时调用。
// 默认关闭：不设 WB2A_SHAPE_MAX_BYTES 就完全维持现状。
func ShapeOptionsFromEnv() ShapeOptions {
	var o ShapeOptions
	if v := strings.TrimSpace(os.Getenv("WB2A_SHAPE_MAX_BYTES")); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
			o.MaxBytes = n
		}
	}
	if v := strings.TrimSpace(os.Getenv("WB2A_SHAPE_MAX_IMAGES")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			o.MaxImages = n
		}
	}
	if o.MaxImages <= 0 {
		o.MaxImages = defaultShapeMaxImages
	}
	return o
}

// shapeResult 一次整形的统计（/status 与日志口径）。
type shapeResult struct {
	ImagesBefore int
	ImagesAfter  int
	Deduped      int // 同图去重掉的数量
	Dropped      int // 超张数上限丢掉的数量
	Evicted      int // 超字节预算换成文字占位的数量
	OverBudget   bool
	BytesBefore  int
	BytesAfter   int
}

// changed 报告本次整形是否真的动了 body（用于计数与「零回归」判定）。
func (r shapeResult) changed() bool { return r.Deduped+r.Dropped+r.Evicted > 0 }

// shapeCounters 进程内累计计数（/status 的 shape 段）。重启清零，与其它进程内
// 观测口径一致。
var shapeCounters struct {
	requests   atomic.Int64
	imagesIn   atomic.Int64
	deduped    atomic.Int64
	dropped    atomic.Int64
	evicted    atomic.Int64
	overBudget atomic.Int64
	bytesSaved atomic.Int64
}

// ShapeStats 返回整形累计计数（/status 用；只增键，关闭时全 0）。
func ShapeStats() map[string]int64 {
	return map[string]int64{
		"requests":    shapeCounters.requests.Load(),
		"images_in":   shapeCounters.imagesIn.Load(),
		"deduped":     shapeCounters.deduped.Load(),
		"dropped":     shapeCounters.dropped.Load(),
		"evicted":     shapeCounters.evicted.Load(),
		"over_budget": shapeCounters.overBudget.Load(),
		"bytes_saved": shapeCounters.bytesSaved.Load(),
	}
}

// imageURLKey 取 image_url part 的内容指纹（URL 字符串的 sha1）。
// base64 data URI 的 URL 天然包含图片内容，同图同 URL 即同图。
func imageURLKey(part json.RawMessage) (string, bool) {
	var p struct {
		Type     string `json:"type"`
		ImageURL struct {
			URL string `json:"url"`
		} `json:"image_url"`
	}
	if json.Unmarshal(part, &p) != nil {
		return "", false
	}
	if p.Type != "image_url" || p.ImageURL.URL == "" {
		return "", false
	}
	sum := sha1.Sum([]byte(p.ImageURL.URL))
	return hex.EncodeToString(sum[:]), true
}

// shapeChatBody 按 opts 整形 chat 请求体。返回的 body 可直接转发；OverBudget
// 为真时调用方应回 413（body 内已无可丢的图）。
//
// 解析失败（非 JSON / messages 不是数组）一律原样返回：整形是尽力而为的护栏，
// 畸形体交给上游按既有路径报错，不在这里改变错误形状。
func shapeChatBody(body []byte, opts ShapeOptions) ([]byte, shapeResult) {
	res := shapeResult{BytesBefore: len(body), BytesAfter: len(body)}
	if !opts.enabled() {
		return body, res
	}
	var top map[string]json.RawMessage
	if json.Unmarshal(body, &top) != nil {
		return body, res
	}
	rawMsgs, ok := top["messages"]
	if !ok {
		return body, res
	}
	var msgs []json.RawMessage
	if json.Unmarshal(rawMsgs, &msgs) != nil || len(msgs) == 0 {
		return body, res
	}

	// 逐条消息取出 content part 数组；content 是字符串/null（纯文本消息）的
	// 原样保留，不参与整形。
	msgObjs := make([]map[string]json.RawMessage, len(msgs))
	parts := make([][]json.RawMessage, len(msgs))
	for i, m := range msgs {
		var obj map[string]json.RawMessage
		if json.Unmarshal(m, &obj) != nil {
			continue
		}
		c, ok := obj["content"]
		if !ok {
			continue
		}
		var ps []json.RawMessage
		if json.Unmarshal(c, &ps) != nil {
			continue
		}
		msgObjs[i], parts[i] = obj, ps
	}

	type imageRef struct{ msg, part int }
	var refs []imageRef
	keys := map[imageRef]string{}
	for i := range msgs {
		for j, p := range parts[i] {
			if key, ok := imageURLKey(p); ok {
				ref := imageRef{i, j}
				refs = append(refs, ref)
				keys[ref] = key
			}
		}
	}
	res.ImagesBefore = len(refs)
	if len(refs) == 0 {
		// 没有图可丢：预算只用来判「这份 body 是否已经超了」，超了由调用方 413，
		// 否则原样转发（零分配）。
		res.OverBudget = len(body) > int(opts.MaxBytes)
		if res.OverBudget {
			shapeCounters.requests.Add(1)
			shapeCounters.overBudget.Add(1)
		}
		return body, res
	}

	// keep 与 parts 同形，true = 转发。先全留，再按去重/限量/预算逐轮丢。
	keep := make([][]bool, len(msgs))
	for i := range parts {
		keep[i] = make([]bool, len(parts[i]))
		for j := range keep[i] {
			keep[i][j] = true
		}
	}

	// 1) 同内容只留最新一份：从尾部倒扫，先见到的是更晚的。
	seen := map[string]bool{}
	for k := len(refs) - 1; k >= 0; k-- {
		key := keys[refs[k]]
		if seen[key] {
			keep[refs[k].msg][refs[k].part] = false
			res.Deduped++
			continue
		}
		seen[key] = true
	}

	// 2) 张数上限：只保留最新的 MaxImages 张（从最旧的开始丢）。
	limit := opts.MaxImages
	if limit <= 0 {
		limit = defaultShapeMaxImages
	}
	kept := 0
	for _, ref := range refs {
		if keep[ref.msg][ref.part] {
			kept++
		}
	}
	for _, ref := range refs {
		if kept <= limit {
			break
		}
		if !keep[ref.msg][ref.part] {
			continue
		}
		keep[ref.msg][ref.part] = false
		kept--
		res.Dropped++
	}

	render := func() []byte {
		out := make([]json.RawMessage, 0, len(msgs))
		for i, m := range msgs {
			if msgObjs[i] == nil {
				out = append(out, m)
				continue
			}
			np := make([]json.RawMessage, 0, len(parts[i]))
			for j, p := range parts[i] {
				if keep[i][j] {
					np = append(np, p)
				}
			}
			if len(np) == 0 {
				np = append(np, json.RawMessage(shapeEmptyContentPlaceholder))
			}
			cb, err := json.Marshal(np)
			if err != nil {
				out = append(out, m)
				continue
			}
			msgObjs[i]["content"] = cb
			mb, err := json.Marshal(msgObjs[i])
			if err != nil {
				out = append(out, m)
				continue
			}
			out = append(out, mb)
		}
		mb, err := json.Marshal(out)
		if err != nil {
			return body
		}
		top["messages"] = mb
		nb, err := json.Marshal(top)
		if err != nil {
			return body
		}
		return nb
	}

	out := render()

	// 3) 仍超预算：按「最旧优先」把图换成文字占位，直到进预算或图丢光。
	if opts.MaxBytes > 0 {
		evicted := map[imageRef]bool{}
		for len(out) > int(opts.MaxBytes) {
			replaced := false
			for _, ref := range refs {
				if !keep[ref.msg][ref.part] || evicted[ref] {
					continue
				}
				parts[ref.msg][ref.part] = json.RawMessage(shapeImagePlaceholder)
				evicted[ref] = true
				res.Evicted++
				replaced = true
				break
			}
			if !replaced {
				break
			}
			out = render()
		}
	}

	res.ImagesAfter = res.ImagesBefore - res.Deduped - res.Dropped - res.Evicted
	res.OverBudget = opts.MaxBytes > 0 && len(out) > int(opts.MaxBytes)
	res.BytesAfter = len(out)

	shapeCounters.requests.Add(1)
	shapeCounters.imagesIn.Add(int64(res.ImagesBefore))
	shapeCounters.deduped.Add(int64(res.Deduped))
	shapeCounters.dropped.Add(int64(res.Dropped))
	shapeCounters.evicted.Add(int64(res.Evicted))
	if res.OverBudget {
		shapeCounters.overBudget.Add(1)
	}
	if saved := res.BytesBefore - res.BytesAfter; saved > 0 {
		shapeCounters.bytesSaved.Add(int64(saved))
	}
	if !res.changed() && !res.OverBudget {
		return body, res
	}
	return out, res
}
