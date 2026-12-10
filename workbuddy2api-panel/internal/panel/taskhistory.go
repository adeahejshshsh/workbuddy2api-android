package panel

import (
	"net/http"
	"strconv"

	"github.com/linguo2625469/workbuddy2api-panel/internal/taskhist"
)

// taskHistory GET /panel/api/tasks?uid=&task=&limit=
//
// 只读展示：写入在 scheduler（见 internal/taskhist）。默认 200 条、上限 1000。
// 有 uid/task 过滤时先全量取回再筛——先截断再过滤会让筛选结果看起来像历史缺失，
// 这条坑在 creditHistory 上已经踩过一次。
func (p *Panel) taskHistory(w http.ResponseWriter, r *http.Request) {
	if p.cfg.Tasks == nil {
		writeErr(w, http.StatusNotImplemented, "task history not available")
		return
	}
	q := r.URL.Query()
	limit := 200
	if v := q.Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			limit = n
		}
	}
	if limit > 1000 {
		limit = 1000
	}
	uid, task := q.Get("uid"), q.Get("task")
	f := taskhist.Filter{UID: uid, Task: task}
	if uid != "" || task != "" {
		f.Limit = 0 // 全量，下面再按 limit 截
	} else {
		f.Limit = limit
	}
	rows, err := p.cfg.Tasks.Read(f)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "read task history: "+err.Error())
		return
	}
	out := make([]map[string]any, 0, limit)
	for _, e := range rows {
		if len(out) >= limit {
			break
		}
		out = append(out, map[string]any{
			"ts":       e.Time,
			"uid":      e.UID,
			"nickname": e.Nickname,
			"realm":    e.Realm,
			"task":     e.Task,
			"trigger":  e.Trigger,
			"ok":       e.OK,
			"status":   e.Status,
			"note":     e.Note,
		})
	}
	// 写盘故障要能被看见：历史功能自己坏了不能静默，否则「查不到记录」会被
	// 误读成「任务没跑」。
	resp := map[string]any{"items": out, "count": len(out)}
	if err := p.cfg.Tasks.Err(); err != nil {
		resp["error"] = err.Error()
	}
	writeJSON(w, http.StatusOK, resp)
}
