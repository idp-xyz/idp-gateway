package application

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"time"

	"go.idp.xyz/idp-gateway/internal/gatewayconfig/adapters/kube"
	"go.idp.xyz/idp-gateway/internal/gatewayconfig/domain"
	"go.idp.xyz/idp-gateway/internal/gatewayconfig/ports"
)

// k8sPollFloor 是两次问集群之间至少隔多久。compose 的 Interval 默认 100 毫秒，那是在读一个回读口；
// 这里每一次都要起 kubectl，还要对每个就绪 Pod 做 port-forward，跟得那么紧没有意义。
const k8sPollFloor = time.Second

// KubernetesPublish 是一次 publish-kubernetes 要用的东西（docs/adr/ADR-0026.md）。
// 单机的 publish 不走这里：不给这条命令时，compose 的发布、对账、重启、看守与以前相同。
type KubernetesPublish struct {
	Snapshot     domain.Snapshot
	Client       *kube.Client
	ReadBack     func(address string) (ports.ReadBack, error)
	ReadbackPort int
	Staging      ports.Staging
	History      ports.History
	Meta         ReleaseMeta
	Timing       Timing
}

// PublishKubernetes 把一份快照发到集群上的一个 Deployment。
//
// 顺序：拒绝带环境变量引用的快照；用锁定镜像离线加载，得到期望摘要，这一步失败就不再调用会改集群的 kubectl；
// 建不可变 ConfigMap（同名同正文则复用，同名不同正文则 REFUSED）；把快照卷的 ConfigMap 名字改成新的，
// 由 Deployment 滚动替换（maxUnavailable 不改）。config 段与当前 Pod 不同时仍然发布：滚动本身会重启进程，
// 不再另做一次 docker restart。时限内每个就绪 Pod 的回读摘要都等于期望值才是 ACTIVE。
// 否则把卷指回原来的 ConfigMap，再等一轮。指回去之后对得上是 RESTORED，对不上是 UNKNOWN。
// 失败的 ConfigMap 和原来的 ConfigMap 都不删。
//
// 返回错误表示 Deployment 没有被改到新快照上（退出码 1）。改过之后不再返回错误，结局在 Result 里。
func PublishKubernetes(ctx context.Context, req KubernetesPublish) (Result, error) {
	result := Result{Snapshot: req.Snapshot.ID()}
	if req.Client == nil || req.ReadBack == nil || req.Staging == nil {
		return result, errors.New("gatewayconfig: kubernetes publish needs a cluster client, a read-back and offline load")
	}
	if req.ReadbackPort < 1 || req.ReadbackPort > 65535 {
		return result, fmt.Errorf("gatewayconfig: read-back port %d", req.ReadbackPort)
	}
	if err := req.Timing.check(); err != nil {
		return result, err
	}
	if ok, err := admit(req.Snapshot, &result); !ok {
		return result, err
	}

	staged, err := req.Staging.Load(ctx, req.Snapshot)
	var rejected *ports.RejectedError
	switch {
	case errors.As(err, &rejected):
		result.Outcome, result.Reason = OutcomeRefused, rejected.Reason
		return result, nil
	case err != nil:
		return result, fmt.Errorf("staging: %w", err)
	case !staged.Confirms(staged):
		result.Outcome = OutcomeRefused
		result.Reason = fmt.Sprintf("loaded offline, the snapshot gives synchronized=%t and storage mode %q; it must be synchronized with storage mode %q",
			staged.Synchronized, staged.StorageMode, domain.StorageReadOnly)
		return result, nil
	}
	result.Expected = staged.Digest

	currentName, err := req.Client.VolumeConfigMap(ctx)
	if err != nil {
		return result, err
	}
	previousBody, found, err := req.Client.ConfigMapData(ctx, currentName)
	if err != nil {
		return result, err
	}
	if !found {
		return result, fmt.Errorf("gatewayconfig: deployment volume points at configmap %s, which does not exist", currentName)
	}
	previous, err := domain.NewSnapshot(previousBody)
	if err != nil {
		return result, err
	}
	result.Previous = previous.ID()

	target := kube.ConfigMapName(req.Snapshot)
	existing, exists, err := req.Client.ConfigMapData(ctx, target)
	if err != nil {
		return result, err
	}
	if exists && !bytes.Equal(existing, req.Snapshot.Content()) {
		result.Outcome = OutcomeRefused
		result.Reason = fmt.Sprintf("configmap %s already exists and its config.yaml is not this snapshot; an immutable configmap is not overwritten", target)
		return result, nil
	}

	before, err := readReady(ctx, req)
	if err != nil {
		return result, fmt.Errorf("read-back before publishing: %w", err)
	}
	result.Observed = before
	switch {
	case !before.Synchronized:
		result.Outcome = OutcomePoolNotReady
		result.Reason = "the gateway reports that its last load failed: " + before.LastError
		return result, nil
	case before.StorageMode != domain.StorageReadOnly:
		result.Outcome = OutcomePoolNotReady
		result.Reason = fmt.Sprintf("the gateway reports storage mode %q, not %q", before.StorageMode, domain.StorageReadOnly)
		return result, nil
	case !before.SameBuild(staged):
		// 这条命令不改容器镜像。构建不同时离线加载的摘要说明不了 Pod 里会怎样，不滚动。
		result.Outcome = OutcomeRefused
		result.Reason = fmt.Sprintf("the running pods report agentgateway %s (%s), the offline load used %s (%s); publish-kubernetes does not change the container image",
			before.Version, before.Revision, staged.Version, staged.Revision)
		return result, nil
	}
	// config 段不同照样发。滚动会把 Pod 换掉，启动设置跟着新进程生效。不另做 docker restart。
	result.Restart = staged.Settings.Differing(before.Settings)

	already := currentName == target && before.Confirms(staged)
	publisher := &Publisher{
		watch:   watch{now: time.Now, sleep: sleep},
		history: req.History,
		meta:    req.Meta,
	}
	seen := survey{staged: staged, before: before, previous: previous, hadPrevious: true, differing: result.Restart}
	led, err := publisher.begin(ctx, req.Snapshot, seen, &result, releaseOptions{})
	if err != nil {
		return result, err
	}
	if already {
		result.Outcome = OutcomeActive
		led.finish(ctx, &result)
		return result, nil
	}
	if err := led.applying(ctx, domain.StepPatchDeployment); err != nil {
		return result, err
	}
	if !exists {
		if err := req.Client.ApplyImmutableConfigMap(ctx, target, req.Snapshot.Content()); err != nil {
			failHistory(led, "creating the configmap failed; the deployment was not patched: "+err.Error())
			return result, err
		}
		got, ok, gerr := req.Client.ConfigMapData(ctx, target)
		if gerr != nil || !ok || !bytes.Equal(got, req.Snapshot.Content()) {
			err := fmt.Errorf("gatewayconfig: configmap %s was not stored as the snapshot bytes", target)
			failHistory(led, err.Error())
			return result, err
		}
	}
	if currentName != target {
		if err := req.Client.PatchVolumeConfigMap(ctx, target); err != nil {
			failHistory(led, "patching the deployment failed; it was left on "+currentName+": "+err.Error())
			return result, err
		}
		result.Replaced = true
	}
	led.observing(ctx, &result)

	observed, confirmed, why := waitPods(ctx, req, req.Timing, staged)
	if observed != nil {
		result.Observed = *observed
	}
	if confirmed {
		result.Outcome = OutcomeActive
		led.finish(ctx, &result)
		return result, nil
	}
	// 卷的名字没变过：没有可以指回去的另一份。不打一份同样的补丁，免得再滚一次。
	if currentName == target {
		result.Outcome = OutcomeUnknown
		result.Reason = why
		led.finish(ctx, &result)
		return result, nil
	}
	result = restoreVolume(ctx, req, result, before, currentName, why)
	led.finish(ctx, &result)
	return result, nil
}

func failHistory(led *ledger, reason string) {
	if led == nil {
		return
	}
	_ = led.write(context.Background(), domain.ReleaseStep{State: domain.StateFailed, Reason: reason})
}

// readReady 在动手之前读每一个就绪 Pod。滚动还没完成、没有就绪 Pod、或者副本之间对不上，就不发布。
func readReady(ctx context.Context, req KubernetesPublish) (domain.Observation, error) {
	names, replicas, complete, err := req.Client.ReadyPods(ctx)
	if err != nil {
		return domain.Observation{}, err
	}
	if !complete || len(names) != replicas || len(names) == 0 {
		return domain.Observation{}, fmt.Errorf("the deployment is not fully rolled out (%d ready pods, %d replicas)", len(names), replicas)
	}
	var first domain.Observation
	for i, name := range names {
		seen, err := observePod(ctx, req, name)
		if err != nil {
			return domain.Observation{}, fmt.Errorf("pod %s: %w", name, err)
		}
		if seen.Digest == "" {
			return domain.Observation{}, fmt.Errorf("pod %s did not report a digest", name)
		}
		if i == 0 {
			first = seen
			continue
		}
		if seen.Digest != first.Digest || seen.Synchronized != first.Synchronized || seen.StorageMode != first.StorageMode {
			return domain.Observation{}, fmt.Errorf("pod %s reports digest %s, pod %s reports digest %s", names[0], first.Digest, name, seen.Digest)
		}
	}
	return first, nil
}

func observePod(ctx context.Context, req KubernetesPublish, pod string) (domain.Observation, error) {
	port, err := freeLoopbackPort()
	if err != nil {
		return domain.Observation{}, err
	}
	fwd, cancel := context.WithCancel(ctx)
	defer cancel()
	errCh := make(chan error, 1)
	go func() {
		errCh <- req.Client.PortForward(fwd, pod, port, req.ReadbackPort)
	}()
	address := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	if err := waitAccept(ctx, address, errCh); err != nil {
		return domain.Observation{}, err
	}
	reader, err := req.ReadBack(address)
	if err != nil {
		return domain.Observation{}, err
	}
	return reader.Observe(ctx)
}

func freeLoopbackPort() (int, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	port := listener.Addr().(*net.TCPAddr).Port
	if err := listener.Close(); err != nil {
		return 0, err
	}
	return port, nil
}

func waitAccept(ctx context.Context, address string, errCh <-chan error) error {
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	dialer := net.Dialer{Timeout: 50 * time.Millisecond}
	for {
		conn, err := dialer.DialContext(ctx, "tcp", address)
		if err == nil {
			conn.Close()
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case ferr := <-errCh:
			if ferr == nil {
				return errors.New("port-forward exited before the local port accepted a connection")
			}
			return fmt.Errorf("port-forward: %w", ferr)
		case <-deadline.C:
			return fmt.Errorf("port-forward did not accept connections on %s", address)
		case <-ticker.C:
		}
	}
}

// waitPods 等到滚动完成，并且每个就绪 Pod 的回读都确认 want。没等到时返回原因。
func waitPods(ctx context.Context, req KubernetesPublish, timing Timing, staged domain.Observation) (*domain.Observation, bool, string) {
	poll := timing.Interval
	if poll < k8sPollFloor {
		poll = k8sPollFloor
	}
	started := time.Now()
	var last *domain.Observation
	why := "the gateway could not be read"
	for {
		elapsed := time.Since(started)
		if elapsed >= timing.Timeout {
			return last, false, fmt.Sprintf("%s (waited %s)", why, timing.Timeout)
		}
		names, replicas, complete, err := req.Client.ReadyPods(ctx)
		switch {
		case err != nil:
			why = err.Error()
		case !complete || len(names) != replicas || len(names) == 0:
			why = fmt.Sprintf("rollout is not complete (%d ready pods, %d replicas)", len(names), replicas)
		default:
			matched := true
			var seen domain.Observation
			for _, name := range names {
				observed, oerr := observePod(ctx, req, name)
				if oerr != nil {
					matched = false
					why = "pod " + name + ": " + oerr.Error()
					break
				}
				last = &observed
				seen = observed
				if !observed.Confirms(staged) {
					matched = false
					why = fmt.Sprintf("pod %s reports digest %s and storage mode %q; expected digest %s", name, observed.Digest, observed.StorageMode, staged.Digest)
					if !observed.Synchronized {
						why = "pod " + name + " could not load it: " + observed.LastError
					}
					break
				}
			}
			if matched && elapsed >= timing.Settle {
				return &seen, true, ""
			}
			if matched {
				why = "the gateway was only read before the settling period was over"
			}
		}
		remain := timing.Timeout - time.Since(started)
		step := poll
		if step > remain {
			step = remain
		}
		if step <= 0 {
			continue
		}
		if err := sleep(ctx, step); err != nil {
			return last, false, "interrupted while waiting for the gateway: " + err.Error()
		}
	}
}

// restoreVolume 把快照卷指回发布前的 ConfigMap，再等一轮。不删除任何 ConfigMap。
func restoreVolume(ctx context.Context, req KubernetesPublish, result Result, before domain.Observation, previousName, why string) Result {
	steady := context.WithoutCancel(ctx)
	if err := req.Client.PatchVolumeConfigMap(steady, previousName); err != nil {
		result.Outcome = OutcomeUnknown
		result.Reason = why + "; pointing the deployment back at configmap " + previousName + " failed: " + err.Error()
		return result
	}
	budget, cancel := context.WithTimeout(steady, req.Timing.Timeout)
	defer cancel()
	observed, confirmed, reason := waitPods(budget, req, req.Timing, before)
	if observed != nil {
		result.Observed = *observed
	}
	if confirmed {
		result.Outcome = OutcomeRestored
		result.Reason = why
		return result
	}
	result.Outcome = OutcomeUnknown
	result.Reason = why + "; the deployment points at configmap " + previousName + " again but ready pods did not report the previous digest: " + reason
	return result
}
