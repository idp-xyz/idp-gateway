package domain

import (
	"fmt"
	"strconv"
	"strings"
)

// OpsTarget 是一个给运维控制台的只读口：看守的操作员口（keeper_ops），或 Fabric 适配器的状态口（fabric_status）。
// 池清单里不写就是「没有配」（docs/adr/ADR-0032.md 决策 9、10）。认一个池是不是由 Fabric 发布的，靠的就是
// 它有没有 fabric_status，不看发布历史里的 route_intent（永远为空）。
type OpsTarget struct {
	// Address 是 host:port，主机要写出来。
	Address string `json:"address"`
	// ServerName 是验服务端证书用的名字。
	ServerName string `json:"server_name"`
	// CA 是签发那个口服务端证书的 CA（PEM 文件）；不写则用 --client-ca。
	CA string `json:"ca,omitempty"`
}

func (t *OpsTarget) check(pool, field string) error {
	if t == nil {
		return nil
	}
	if !hostPort(t.Address) {
		return fmt.Errorf("pools: pool %q: %s.address must be host:port, with the host written out", pool, field)
	}
	if t.ServerName == "" {
		return fmt.Errorf("pools: pool %q: %s.server_name is required", pool, field)
	}
	return nil
}

// checkOps 检查一个池的两个可选的只读口。Fabric 的状态口只有出站池有：gateway-fabric 只发布出站池。
func (p Pool) checkOps() error {
	if err := p.KeeperOps.check(p.Name, "keeper_ops"); err != nil {
		return err
	}
	if err := p.FabricStatus.check(p.Name, "fabric_status"); err != nil {
		return err
	}
	if p.FabricStatus != nil && p.Kind != KindEgress {
		return fmt.Errorf("pools: pool %q: fabric_status is only for egress pools", p.Name)
	}
	return nil
}

// hostPort：host:port，主机写出来（不是只有端口），端口是 1 到 65535。域名里不能有这个检查要拒绝的字符；
// 域名不解析，IPv6 写成 [::1]:9。
func hostPort(address string) bool {
	i := strings.LastIndex(address, ":")
	if i <= 0 || strings.ContainsAny(address, " \t\r\n/") {
		return false
	}
	host := address[:i]
	if strings.Contains(host, ":") && !(strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]")) {
		return false
	}
	n, err := strconv.Atoi(address[i+1:])
	return err == nil && n >= 1 && n <= 65535 && host != "[]"
}
