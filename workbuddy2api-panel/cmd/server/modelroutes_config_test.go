package main

// models.routes 的配置面校验（上游 #20，`650aa12b`）：写错的值在保存时就点名第几项。
// 静默跳过等于「配了不生效」，运维只能靠抓包发现规则没被用上。

import (
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/livecfg"
)

func TestNormalizeModelRoutes(t *testing.T) {
	c := Default()
	c.Models.Routes = []livecfg.ModelRoute{
		{Match: "  m-both ", Target: " global:m-both ", OverrideCatalog: true},
		{Match: "glm-*", Target: "glm-4.6"},
	}
	if err := c.normalizeModelRoutes(); err != nil {
		t.Fatalf("合法配置被拒: %v", err)
	}
	if c.Models.Routes[0].Match != "m-both" || c.Models.Routes[0].Target != "global:m-both" {
		t.Fatalf("应去掉两端空白: %+v", c.Models.Routes[0])
	}

	bad := []struct {
		name string
		rt   livecfg.ModelRoute
	}{
		{"空 match", livecfg.ModelRoute{Match: "", Target: "x"}},
		{"空 target", livecfg.ModelRoute{Match: "x", Target: ""}},
		{"target 带通配", livecfg.ModelRoute{Match: "x", Target: "global:glm-*"}},
		{"match 带域前缀", livecfg.ModelRoute{Match: "cn:x", Target: "y"}},
		{"target 前缀非法", livecfg.ModelRoute{Match: "x", Target: "globall:y"}},
		{"target 缺模型名", livecfg.ModelRoute{Match: "x", Target: "global:"}},
	}
	for _, c2 := range bad {
		cc := Default()
		cc.Models.Routes = []livecfg.ModelRoute{c2.rt}
		if err := cc.normalizeModelRoutes(); err == nil {
			t.Errorf("%s 应报错: %+v", c2.name, c2.rt)
		}
	}
}
