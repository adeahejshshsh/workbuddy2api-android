package proxypool

// 「没有可用代理」要说得出来是哪一类（issue #317）。
//
// 此前只有一句 no healthy proxy available，运维看到它会去怀疑线路是不是断了；
// 实际可能是节点全被手工停用、或者进程刚起还没探过。三类成因分别写在括号里。

import (
	"testing"
)

func TestSelectNoHealthyExplainsWhy(t *testing.T) {
	m := testManager(t, "")
	unhealthyID := addProxy(t, m, "http://1.2.3.4:8080")
	disabledID := addProxy(t, m, "http://5.6.7.8:8080")
	addProxy(t, m, "http://9.9.9.9:8080") // 从未探测：status 为空

	m.mu.Lock()
	m.health[unhealthyID] = health{status: "unhealthy"}
	for i := range m.data.Nodes {
		if m.data.Nodes[i].ID == disabledID {
			m.data.Nodes[i].Enabled = false
		}
	}
	m.mu.Unlock()

	_, _, err := m.selectLocked("acct", "cn")
	if err == nil {
		t.Fatal("没有任何 healthy 节点时应报错，不能静默直连")
	}
	want := "proxy route: no healthy proxy available (3 node(s): 1 unhealthy, 1 disabled, 1 not probed yet)"
	if err.Error() != want {
		t.Errorf("err=%q\nwant %q", err.Error(), want)
	}
}
