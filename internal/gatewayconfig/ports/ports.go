// Package ports 是配置发布对外部的要求：发布之前在哪里试着加载一份快照，快照怎么送到一个池的
// 网关那里，网关在跑什么从哪里读，网关进程怎么重启，池的容器死了怎么起回来，池里另外照看的服务怎么看。
//
// 这几样都是对着一个池说的。平台不同，实现不同；第一期是单机上的 docker compose
// （docs/adr/ADR-0010.md 第 10 条）。
package ports

import (
	"context"
	"errors"

	"go.idp.xyz/idp-gateway/internal/gatewayconfig/domain"
)

// ErrBusy 表示这个池此刻有另一次发布在进行。
var ErrBusy = errors.New("gatewayconfig: another publication to this pool is in progress")

// RejectedError 表示网关加载不了这份快照：它拿这份文件启动不起来。
type RejectedError struct {
	// Reason 是网关自己说的原因。
	Reason string
}

func (e *RejectedError) Error() string {
	return "gatewayconfig: the gateway cannot load the snapshot: " + e.Reason
}

// Staging 在发布之前离线加载一份快照：用要部署的那个镜像另起一个网关，不接流量，不碰任何池。
type Staging interface {
	// Load 返回那个网关加载这份快照之后报告的运行配置，发布时拿它当期望值。
	// 网关加载不了这份快照时返回 *RejectedError；别的错误表示这一步没做成，说明不了快照的好坏。
	Load(ctx context.Context, snapshot domain.Snapshot) (domain.Observation, error)
}

// Delivery 是一个池的网关读配置的地方。往那里写的只有发布器。
type Delivery interface {
	// Hold 取得往那里写的独占权，直到调用返回的函数为止。已经被占着时返回 ErrBusy，不等。
	Hold(ctx context.Context) (release func(), err error)
	// Current 返回现在放在那里的内容；那里还什么都没有时 ok 为假。
	Current(ctx context.Context) (snapshot domain.Snapshot, ok bool, err error)
	// Put 把那里的内容整份换成这份快照。网关读到的要么是换之前的整份，要么是这一份，
	// 不会是写了一半的。返回错误时不保证是哪一份。
	Put(ctx context.Context, snapshot domain.Snapshot) error
	// Confirmed 返回这个池上最后一次得到确认的发布；还没有过时 ok 为假。
	// 记录读得到却不成样子时返回错误：这时既不能当它没有，也不能照着它做。
	Confirmed(ctx context.Context) (confirmation domain.Confirmation, ok bool, err error)
	// Confirm 记下这份快照已经在这个池上得到确认，盖掉上一条。记录和配置放在一起：
	// 发布器中途死了，下一个占到这个池的从它知道该放回哪一份。它只记最后一条，是下发的依据；
	// 发布过什么、什么结局，在 History 里（ADR-0013）。
	Confirm(ctx context.Context, confirmation domain.Confirmation) error
}

// LogDriver 报告池里网关容器的日志驱动（docker inspect 的 HostConfig.LogConfig.Type：syslog、local、none、json-file）。
// 驱动是容器的创建参数，只有重建容器才会变。读不到（容器不在、docker 不答、没有给项目名）时返回错误。
type LogDriver interface {
	GatewayLogDriver(ctx context.Context) (string, error)
}

// ReadBack 读一个池里的网关此刻在跑什么。
type ReadBack interface {
	// Observe 返回错误表示这一次没有读到：网关够不着，或答的不是预期的东西。
	Observe(ctx context.Context) (domain.Observation, error)
}

// Process 是一个池里的网关进程。
type Process interface {
	// Verify 报告它管的是不是读这个池的配置的那个网关；不是时返回错误。它不改变任何东西。
	Verify(ctx context.Context) error
	// Restart 让网关停下再起来。返回时新的进程已经被启动，但不保证它起得来：那要经回读口看。
	// 停下之前在途的请求有多久做完，由池的部署决定。开始之后不随 ctx 取消。
	Restart(ctx context.Context) error
}

// Pool 是单机上一个池里常驻的那几个容器，和启动这个池的那条命令。只有单机上才有它：
// 别的平台上，容器死了由平台自己起回来。
type Pool interface {
	// Members 报告三个常驻容器此刻的样子。
	Members(ctx context.Context) (domain.Members, error)
	// Start 跑启动这个池的命令：没有在跑的容器按部署规定的先后起起来，网关启动之前先把确认过的那份
	// 配置放到位，回读对上了才开前置代理。在跑着的容器它不动。返回错误表示有一步没有通过，
	// 它后面的容器没有启动。开始之后不随 ctx 取消。
	Start(ctx context.Context) error
	// StopDependents 停下接在网络命名空间里的两个容器：前置代理先停，然后是网关。
	// 占着命名空间的那个它不动。开始之后不随 ctx 取消。
	StopDependents(ctx context.Context) error
}

// Others 是单机上一个池里另外几个常驻的服务：叠加文件里的 gateway-authz、签名器、两个协调器那样的
// （docs/adr/ADR-0024.md）。它们死了，看守跑的也是 Pool.Start；其中网关经出口规则按名字连的那几个换了地址，
// 看守让出口规则重新解析，再让网关重新起来。
type Others interface {
	// Services 报告这几个服务各自的每个容器此刻的样子，按给的先后。docker compose run 临时起的不算。
	Services(ctx context.Context, names []string) ([]domain.Service, error)
	// Forget 让网关所在的网络命名空间里的出口规则丢掉钉住的每一个地址，按现在的解析重新钉一遍。
	// 在跑着的网关不跟着变：它还连它记着的地址。开始之后不随 ctx 取消。
	Forget(ctx context.Context) error
}

// ErrImageRecreate 表示换镜像时，变量文件里的 GATEWAY_IMAGE 已经整份写好，
// 但是按这份文件重建网关没有成功。错误里不带 docker 的输出：那份输出里可能有仓库的令牌。
var ErrImageRecreate = errors.New("gatewayconfig: recreating the gateway image failed")

// ImageSwap 是单机上换网关镜像的那一层（ADR-0010 第 10 条「要重启网关的变更」）。
// 它读容器现在的镜像引用，核对挂载，再把 compose 的变量文件指到另一个摘要上并只重建那一个服务。
type ImageSwap interface {
	// Current 返回容器现在的镜像引用。容器挂的不是这个池的配置目录时返回错误，什么都不改。
	Current(ctx context.Context) (reference string, err error)
	// PointAt 把变量文件里的 GATEWAY_IMAGE 改成 reference，再 force-recreate 那个服务。
	// 变量文件要么还是原来的整份，要么已经是改完的整份，不会停在写了一半。
	// 文件改好了但重建没有成功时返回 ErrImageRecreate。
	PointAt(ctx context.Context, reference string) error
}
