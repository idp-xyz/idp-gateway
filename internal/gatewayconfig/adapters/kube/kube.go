// Package kube 用本机的 kubectl 命令行看一个集群、改一个 Deployment 上的快照卷（docs/adr/ADR-0026.md）。
// 不链接 client-go。每一次调用都带 --kubeconfig，不读也不写默认的 ~/.kube/config。
package kube

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"go.idp.xyz/idp-gateway/internal/gatewayconfig/adapters/scratch"
	"go.idp.xyz/idp-gateway/internal/gatewayconfig/domain"
)

// Runner 执行一条 kubectl。argv 是参数，不含二进制名字；调用方已经放上 --kubeconfig。
// 返回的字符串是标准输出和标准错误合在一起。命令没跑完就随 ctx 结束。
type Runner func(ctx context.Context, argv ...string) (string, error)

// ConfigMapPrefix 是快照 ConfigMap 的名字前缀。后面接内容摘要的前 12 位十六进制（Snapshot.ShortID）。
const ConfigMapPrefix = "agentgateway-snapshot-"

// dnsLabel 是 Kubernetes 对象名字里允许的写法。用来挡住会变成另一个参数的名字。
var dnsLabel = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)

// Config 说明要操作的那个 Deployment，以及 kubectl 怎么跑。
type Config struct {
	// Kubeconfig 是集群凭据文件，必须是绝对路径。
	Kubeconfig string
	Namespace  string
	Deployment string
	// Container 是 Pod 里的网关容器。就绪与否看它，不看别的容器。
	Container string
	// Volume 是 Pod 模板里挂快照的那个卷的名字。
	Volume string
	// Runner 为零时用本机的 kubectl。
	Runner Runner
}

// Client 对着一个 Deployment 做发布要用的那几步。
type Client struct {
	kubeconfig string
	namespace  string
	deployment string
	container  string
	volume     string
	run        Runner
}

// Exec 跑本机的 kubectl。环境里的 KUBECONFIG 会被拿掉，只认参数里的 --kubeconfig。
func Exec(ctx context.Context, argv ...string) (string, error) {
	if len(argv) == 0 {
		return "", errors.New("kube: kubectl needs arguments")
	}
	command := exec.CommandContext(ctx, "kubectl", argv...)
	env := make([]string, 0, len(os.Environ()))
	for _, entry := range os.Environ() {
		if strings.HasPrefix(entry, "KUBECONFIG=") {
			continue
		}
		env = append(env, entry)
	}
	command.Env = env
	out, err := command.CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("%w: %s", err, lastLine(string(out)))
	}
	return string(out), nil
}

// New 检查名字和 kubeconfig。它不在这里连接集群。
func New(config Config) (*Client, error) {
	if config.Kubeconfig == "" || !filepath.IsAbs(config.Kubeconfig) {
		return nil, fmt.Errorf("kube: kubeconfig must be an absolute path, got %q", config.Kubeconfig)
	}
	info, err := os.Stat(config.Kubeconfig)
	if err != nil || info.IsDir() {
		return nil, fmt.Errorf("kube: kubeconfig %q is not a file", config.Kubeconfig)
	}
	for what, name := range map[string]string{
		"namespace": config.Namespace, "deployment": config.Deployment,
		"container": config.Container, "volume": config.Volume,
	} {
		if !dnsLabel.MatchString(name) || len(name) > 63 {
			return nil, fmt.Errorf("kube: %s %q is not a DNS label", what, name)
		}
	}
	runner := config.Runner
	if runner == nil {
		runner = Exec
	}
	return &Client{
		kubeconfig: config.Kubeconfig, namespace: config.Namespace, deployment: config.Deployment,
		container: config.Container, volume: config.Volume, run: runner,
	}, nil
}

// ConfigMapName 是这份快照对应的不可变 ConfigMap 的名字。
func ConfigMapName(snapshot domain.Snapshot) string {
	return ConfigMapPrefix + snapshot.ShortID()
}

func (c *Client) kubectl(ctx context.Context, args ...string) (string, error) {
	argv := append([]string{"--kubeconfig", c.kubeconfig}, args...)
	return c.run(ctx, argv...)
}

// ConfigMapData 读出 ConfigMap 里的 config.yaml。没有这个对象时 found 为假，err 为空。
func (c *Client) ConfigMapData(ctx context.Context, name string) ([]byte, bool, error) {
	if !dnsLabel.MatchString(name) || len(name) > 253 {
		return nil, false, fmt.Errorf("kube: configmap name %q", name)
	}
	out, err := c.kubectl(ctx, "get", "configmap", name, "-n", c.namespace, "-o", "json")
	if err != nil {
		if notFound(out) || notFound(err.Error()) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("kube: get configmap %s: %w", name, err)
	}
	var doc struct {
		Data map[string]string `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		return nil, false, fmt.Errorf("kube: configmap %s: %w", name, err)
	}
	text, ok := doc.Data[scratch.ConfigFile]
	if !ok {
		return nil, false, fmt.Errorf("kube: configmap %s has no %s key", name, scratch.ConfigFile)
	}
	return []byte(text), true, nil
}

// ApplyImmutableConfigMap 新建一份 immutable ConfigMap，正文是快照。已存在的不在这里改。
func (c *Client) ApplyImmutableConfigMap(ctx context.Context, name string, data []byte) error {
	if !dnsLabel.MatchString(name) || len(name) > 253 {
		return fmt.Errorf("kube: configmap name %q", name)
	}
	manifest := map[string]any{
		"apiVersion": "v1",
		"kind":       "ConfigMap",
		"metadata": map[string]string{
			"name":      name,
			"namespace": c.namespace,
		},
		"immutable": true,
		"data":      map[string]string{scratch.ConfigFile: string(data)},
	}
	raw, err := json.Marshal(manifest)
	if err != nil {
		return err
	}
	file, err := os.CreateTemp("", "idp-gateway-snapshot-*.json")
	if err != nil {
		return fmt.Errorf("kube: %w", err)
	}
	path := file.Name()
	defer os.Remove(path)
	if _, err := file.Write(raw); err != nil {
		file.Close()
		return fmt.Errorf("kube: %w", err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("kube: %w", err)
	}
	if _, err := c.kubectl(ctx, "apply", "-n", c.namespace, "-f", path); err != nil {
		return fmt.Errorf("kube: apply configmap %s: %w", name, err)
	}
	return nil
}

type deploymentDoc struct {
	Metadata struct {
		Generation int64 `json:"generation"`
	} `json:"metadata"`
	Spec struct {
		Replicas *int `json:"replicas"`
		Selector struct {
			MatchLabels map[string]string `json:"matchLabels"`
		} `json:"selector"`
		Template struct {
			Spec struct {
				Volumes []struct {
					Name      string `json:"name"`
					ConfigMap *struct {
						Name string `json:"name"`
					} `json:"configMap"`
				} `json:"volumes"`
			} `json:"spec"`
		} `json:"template"`
	} `json:"spec"`
	Status struct {
		ObservedGeneration int64 `json:"observedGeneration"`
		Replicas           int   `json:"replicas"`
		UpdatedReplicas    int   `json:"updatedReplicas"`
		AvailableReplicas  int   `json:"availableReplicas"`
		Conditions         []struct {
			Type   string `json:"type"`
			Status string `json:"status"`
			Reason string `json:"reason"`
		} `json:"conditions"`
	} `json:"status"`
}

func (c *Client) deployment(ctx context.Context) (deploymentDoc, error) {
	var doc deploymentDoc
	out, err := c.kubectl(ctx, "get", "deployment", c.deployment, "-n", c.namespace, "-o", "json")
	if err != nil {
		return doc, fmt.Errorf("kube: get deployment %s: %w", c.deployment, err)
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		return doc, fmt.Errorf("kube: deployment %s: %w", c.deployment, err)
	}
	return doc, nil
}

// VolumeConfigMap 返回快照卷现在指着的 ConfigMap 名字。
func (c *Client) VolumeConfigMap(ctx context.Context) (string, error) {
	doc, err := c.deployment(ctx)
	if err != nil {
		return "", err
	}
	index, name, err := volumeConfigMap(doc, c.volume)
	if err != nil {
		return "", err
	}
	if index < 0 || name == "" {
		return "", fmt.Errorf("kube: deployment %s volume %s does not name a configmap", c.deployment, c.volume)
	}
	return name, nil
}

func volumeConfigMap(doc deploymentDoc, volume string) (int, string, error) {
	for i, item := range doc.Spec.Template.Spec.Volumes {
		if item.Name != volume {
			continue
		}
		if item.ConfigMap == nil || item.ConfigMap.Name == "" {
			return i, "", fmt.Errorf("kube: volume %s has no configMap name", volume)
		}
		return i, item.ConfigMap.Name, nil
	}
	return -1, "", fmt.Errorf("kube: deployment has no volume %s", volume)
}

// PatchVolumeConfigMap 只改快照卷的 ConfigMap 名字。滚动策略（含 maxUnavailable）不在这份补丁里。
func (c *Client) PatchVolumeConfigMap(ctx context.Context, configMapName string) error {
	if !dnsLabel.MatchString(configMapName) || len(configMapName) > 253 {
		return fmt.Errorf("kube: configmap name %q", configMapName)
	}
	doc, err := c.deployment(ctx)
	if err != nil {
		return err
	}
	index, _, err := volumeConfigMap(doc, c.volume)
	if err != nil {
		return err
	}
	patch := fmt.Sprintf(`[{"op":"replace","path":"/spec/template/spec/volumes/%d/configMap/name","value":"%s"}]`, index, configMapName)
	if _, err := c.kubectl(ctx, "patch", "deployment", c.deployment, "-n", c.namespace, "--type=json", "-p", patch); err != nil {
		return fmt.Errorf("kube: patch deployment %s: %w", c.deployment, err)
	}
	return nil
}

// ReadyPods 列出就绪的、没有在删除的 Pod（指定容器也就绪），以及滚动是否已经完成、期望副本数。
func (c *Client) ReadyPods(ctx context.Context) (pods []string, replicas int, complete bool, err error) {
	doc, err := c.deployment(ctx)
	if err != nil {
		return nil, 0, false, err
	}
	replicas = 1
	if doc.Spec.Replicas != nil {
		replicas = *doc.Spec.Replicas
	}
	selector, err := labelSelector(doc.Spec.Selector.MatchLabels)
	if err != nil {
		return nil, replicas, false, err
	}
	out, err := c.kubectl(ctx, "get", "pods", "-n", c.namespace, "-l", selector, "-o", "json")
	if err != nil {
		return nil, replicas, false, fmt.Errorf("kube: get pods: %w", err)
	}
	names, err := readyPodNames(out, c.container)
	if err != nil {
		return nil, replicas, false, err
	}
	return names, replicas, rolloutComplete(doc, replicas), nil
}

func labelSelector(labels map[string]string) (string, error) {
	if len(labels) == 0 {
		return "", errors.New("kube: the deployment selector has no labels")
	}
	keys := make([]string, 0, len(labels))
	for key := range labels {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, key := range keys {
		value := labels[key]
		if strings.ContainsAny(key+value, ",= ") || key == "" {
			return "", fmt.Errorf("kube: selector label %q=%q cannot be passed to kubectl -l", key, value)
		}
		parts = append(parts, key+"="+value)
	}
	return strings.Join(parts, ","), nil
}

// rolloutComplete 与 kubectl rollout status 认的条件相同：代次已经观察到，新副本都起来了，
// 旧副本不在计数里，可用副本不少于更新过的副本。ProgressDeadlineExceeded 不算完成。
func rolloutComplete(doc deploymentDoc, replicas int) bool {
	if doc.Metadata.Generation > doc.Status.ObservedGeneration {
		return false
	}
	for _, condition := range doc.Status.Conditions {
		if condition.Type == "Progressing" && condition.Reason == "ProgressDeadlineExceeded" {
			return false
		}
	}
	if doc.Status.UpdatedReplicas < replicas {
		return false
	}
	if doc.Status.Replicas > doc.Status.UpdatedReplicas {
		return false
	}
	if doc.Status.AvailableReplicas < doc.Status.UpdatedReplicas {
		return false
	}
	return true
}

type podList struct {
	Items []struct {
		Metadata struct {
			Name              string  `json:"name"`
			DeletionTimestamp *string `json:"deletionTimestamp"`
		} `json:"metadata"`
		Status struct {
			Conditions []struct {
				Type   string `json:"type"`
				Status string `json:"status"`
			} `json:"conditions"`
			ContainerStatuses []struct {
				Name  string `json:"name"`
				Ready bool   `json:"ready"`
			} `json:"containerStatuses"`
		} `json:"status"`
	} `json:"items"`
}

func readyPodNames(raw, container string) ([]string, error) {
	var list podList
	if err := json.Unmarshal([]byte(raw), &list); err != nil {
		return nil, fmt.Errorf("kube: pods: %w", err)
	}
	var names []string
	for _, item := range list.Items {
		if item.Metadata.DeletionTimestamp != nil || item.Metadata.Name == "" {
			continue
		}
		ready := false
		for _, condition := range item.Status.Conditions {
			if condition.Type == "Ready" && condition.Status == "True" {
				ready = true
			}
		}
		if !ready {
			continue
		}
		containerReady := false
		for _, status := range item.Status.ContainerStatuses {
			if status.Name == container && status.Ready {
				containerReady = true
			}
		}
		if containerReady {
			names = append(names, item.Metadata.Name)
		}
	}
	sort.Strings(names)
	return names, nil
}

// PortForward 把本机 127.0.0.1:localPort 转到 Pod 的 remotePort，直到 ctx 结束。
// 只绑回环。不进容器。
func (c *Client) PortForward(ctx context.Context, pod string, localPort, remotePort int) error {
	if pod == "" || strings.Contains(pod, "/") || strings.HasPrefix(pod, "-") {
		return fmt.Errorf("kube: pod name %q", pod)
	}
	if localPort < 1 || localPort > 65535 || remotePort < 1 || remotePort > 65535 {
		return fmt.Errorf("kube: port-forward ports %d:%d", localPort, remotePort)
	}
	_, err := c.kubectl(ctx, "port-forward", "-n", c.namespace, "--address", "127.0.0.1",
		"pod/"+pod, fmt.Sprintf("%d:%d", localPort, remotePort))
	if err != nil && ctx.Err() != nil {
		return nil
	}
	return err
}

func notFound(text string) bool {
	return strings.Contains(text, "NotFound") || strings.Contains(text, "not found")
}

func lastLine(output string) string {
	lines := strings.Split(strings.TrimSpace(output), "\n")
	line := strings.TrimSpace(lines[len(lines)-1])
	if len(line) > 300 {
		line = line[:300]
	}
	return line
}
