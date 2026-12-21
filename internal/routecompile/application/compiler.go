// Package application 把编译、可选的原生校验和原子写文件串起来。
// 校验失败时两个输出文件都不写。
package application

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"go.idp.xyz/idp-gateway/internal/routecompile/domain"
	"go.idp.xyz/idp-gateway/internal/routecompile/ports"
)

// Compiler 编译一份规格。Validator 为空时不做原生校验。
type Compiler struct {
	Validator ports.Validator
}

// Result 是编译结果。NativeValidated 只在校验器跑过并且通过时为真。
type Result struct {
	Artifacts       domain.CompiledArtifacts
	NativeValidated bool
	// NativeRounds 是原生校验跑了几轮（没校验为 0；extAuthz 路由不超过 MaxExtAuthzPerRun 时为 1）。
	NativeRounds int
}

// MaxExtAuthzPerRun 是一次 --validate-only 里最多保留 extAuthz 的路由数。
// 锁定的 agentgateway 1.7.0 在 43 条带 extAuthz 的路由（每条 extAuthz.backendTLS 引用 cert、key、root 三个文件，
// 43×3=129 超过 128）起 --validate-only 不返回，42 条以内 0.1 秒就过（ADR-0016 V1.5 的量法）。
// 取 24：离量到的界限差 18 条；就算以后每条 extAuthz 多引用一两个资源（24×5=120），仍在 128 以内。
const MaxExtAuthzPerRun = 24

// PinnedExtAuthzLimit 是锁定的 agentgateway 1.7.0 的 --validate-only 还能返回的带 extAuthz 路由数上限；
// 多于它就不返回（量法见 ADR-0016 V1.5）。分轮的原因在这里，每轮的大小是 MaxExtAuthzPerRun。
// binaryvalidator 的超时说明里写着同一个数，但适配器不引用 application 层，那里是字面量。
const PinnedExtAuthzLimit = 42

// Compile 编译出站规格。gatewayPath 或 policyPath 为空时不写对应的文件。
func (c Compiler) Compile(ctx context.Context, spec domain.CompileSpec, gatewayPath, policyPath, tlsDir, jwksFile string) (Result, error) {
	art, err := domain.Compile(spec)
	return c.finish(ctx, art, err, gatewayPath, policyPath, tlsDir, jwksFile)
}

// CompileIngress 编译入口规格。写文件和原生校验与 Compile 相同。
func (c Compiler) CompileIngress(ctx context.Context, spec domain.IngressSpec, gatewayPath, policyPath, tlsDir, jwksFile string) (Result, error) {
	art, err := domain.CompileIngress(spec)
	return c.finish(ctx, art, err, gatewayPath, policyPath, tlsDir, jwksFile)
}

// CompileAI 编译 AI 规格。写文件和原生校验与 Compile 相同。
func (c Compiler) CompileAI(ctx context.Context, spec domain.AISpec, gatewayPath, policyPath, tlsDir, jwksFile string) (Result, error) {
	art, err := domain.CompileAI(spec)
	return c.finish(ctx, art, err, gatewayPath, policyPath, tlsDir, jwksFile)
}

func (c Compiler) finish(ctx context.Context, art domain.CompiledArtifacts, compileErr error, gatewayPath, policyPath, tlsDir, jwksFile string) (Result, error) {
	if compileErr != nil {
		return Result{}, compileErr
	}
	validated := false
	rounds := 0
	if c.Validator != nil {
		n, err := c.validateRounds(ctx, art, tlsDir, jwksFile)
		if err != nil {
			if errors.Is(err, ports.ErrRefused) {
				return Result{}, &domain.Refusal{Issues: []domain.Issue{{Code: "NATIVE_VALIDATION_FAILED", Reason: err.Error()}}}
			}
			return Result{}, err
		}
		validated = true
		rounds = n
	}
	if err := writeOutputs(gatewayPath, policyPath, art); err != nil {
		return Result{}, err
	}
	return Result{Artifacts: art, NativeValidated: validated, NativeRounds: rounds}, nil
}

// validateRounds 把完整配置交给校验器。extAuthz 路由不超过 MaxExtAuthzPerRun 条时只跑一次、字节与写出的相同；
// 超过时分轮：每轮仍是完整配置，extAuthz 只留在这一轮的那些路由上，每条路由的 extAuthz 恰好在一轮里出现。
// 写出的文件始终是完整配置，与是否分轮无关。返回跑了几轮。
func (c Compiler) validateRounds(ctx context.Context, art domain.CompiledArtifacts, tlsDir, jwksFile string) (int, error) {
	total := len(art.ExtAuthzRoutes)
	if total <= MaxExtAuthzPerRun || art.WithExtAuthz == nil {
		return 1, c.Validator.Validate(ctx, art.GatewayYAML, tlsDir, jwksFile)
	}
	all := make(map[int]struct{}, total)
	for i := 0; i < total; i++ {
		all[i] = struct{}{}
	}
	if !bytes.Equal(art.WithExtAuthz(all), art.GatewayYAML) {
		return 0, errors.New("internal: the full variant differs from the compiled gateway configuration")
	}
	rounds := (total + MaxExtAuthzPerRun - 1) / MaxExtAuthzPerRun
	for k := 0; k < rounds; k++ {
		first := k * MaxExtAuthzPerRun
		last := first + MaxExtAuthzPerRun
		if last > total {
			last = total
		}
		keep := make(map[int]struct{}, last-first)
		for i := first; i < last; i++ {
			keep[i] = struct{}{}
		}
		if err := c.Validator.Validate(ctx, art.WithExtAuthz(keep), tlsDir, jwksFile); err != nil {
			return k, fmt.Errorf("native validation round %d of %d (extAuthz kept on routes %d to %d of %d, %s to %s; the configuration is validated in rounds of at most %d extAuthz routes because 1.7.0 --validate-only does not return when more than %d routes carry extAuthz): %w",
				k+1, rounds, first+1, last, total, art.ExtAuthzRoutes[first], art.ExtAuthzRoutes[last-1], MaxExtAuthzPerRun, PinnedExtAuthzLimit, err)
		}
	}
	return rounds, nil
}

func writeOutputs(gatewayPath, policyPath string, art domain.CompiledArtifacts) error {
	if gatewayPath == "" && policyPath == "" {
		return nil
	}
	if gatewayPath != "" && gatewayPath == policyPath {
		return errors.New("output paths must be different files")
	}
	existed := false
	if gatewayPath != "" {
		if _, err := os.Stat(gatewayPath); err == nil {
			existed = true
		}
		if err := writeAtomic(gatewayPath, art.GatewayYAML); err != nil {
			return err
		}
	}
	if policyPath != "" {
		if err := writeAtomic(policyPath, art.PolicyJSON); err != nil {
			if gatewayPath != "" && !existed {
				os.Remove(gatewayPath)
			}
			return err
		}
	}
	return nil
}

func writeAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".routecompile-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	ok := false
	defer func() {
		if !ok {
			os.Remove(tmp)
		}
	}()
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	ok = true
	return nil
}
