// Package revokerclient 是操作员一侧的客户端：对着一个 gateway-authz 的撤销接口（/v1/egress/revocations）
// 或操作封禁接口（/v1/egress/operation-bans，docs/adr/ADR-0012.md、contracts/gatekeeper/openapi.yaml）
// 发一次请求，把应答归成一个结局。
//
// 只走双向 TLS，出示撤销者自己的证书，按指定的 CA 和名字验证服务端；不跟随重定向，不用环境里的代理，
// 每次一条新连接，不重试。重发是调用方的决定：这个接口是幂等的，但"要不要再发一次"要由看到结局的人来定。
//
// 结局的意思：
//   - 状态码是确定的那几种（401、404、422、400）只看状态码，不读正文，也不把正文带出去；
//   - 500 要读正文才分得出是"撤销已生效但没有写下去"还是别的，读不懂就算 OutcomeUnknown；
//   - 没有拿到应答（连不上、TLS 建不起来、超时、中途断了），或者应答看不懂，都是 OutcomeUnknown：
//     请求可能到了，也可能没到，生效没生效不知道。
package revokerclient

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Path 是撤销接口的路径。
const Path = "/v1/egress/revocations"

// OperationBansPath 是封禁操作的路径。与撤销接口同一个监听、同一个撤销者身份。
const OperationBansPath = "/v1/egress/operation-bans"

// maxBody 是一个应答最多读多少。整张撤销表很小。
const maxBody = 4 << 20

// Outcome 是一次调用的结局。名字是稳定的，写进了命令的帮助和 ADR-0012。
type Outcome string

const (
	// OutcomeRevoked：撤销在 gateway-authz 上生效了（或本来就是撤销的，State.Changed 为 false），也写下去了。
	OutcomeRevoked Outcome = "REVOKED"
	// OutcomeLifted：撤销取消了（或本来就没有撤销）。
	OutcomeLifted Outcome = "LIFTED"
	// OutcomeListed：读到了整张表。
	OutcomeListed Outcome = "LISTED"
	// OutcomeRevokedNotWritten：账户现在被拒绝，但没有写进撤销文件，gateway-authz 重启之后就不是了。
	OutcomeRevokedNotWritten Outcome = "REVOKED_NOT_WRITTEN"
	// OutcomeLiftNotWritten：恢复没有写下去，所以没有恢复：账户仍然被撤销。
	OutcomeLiftNotWritten Outcome = "LIFT_NOT_WRITTEN"
	// OutcomeNotRevoker：401，出示的证书不是撤销者的。什么都没有变。
	OutcomeNotRevoker Outcome = "NOT_REVOKER"
	// OutcomeNoRevoker：404，这个 gateway-authz 没有配置撤销者。
	OutcomeNoRevoker Outcome = "NO_REVOKER_CONFIGURED"
	// OutcomeUnknownAccount：422，不认识的账户，多半是名字敲错了。什么都没有变。
	OutcomeUnknownAccount Outcome = "UNKNOWN_ACCOUNT"
	// OutcomeBanned：封禁在 gateway-authz 上生效了（或本来就是封禁的，State.Changed 为 false），也写下去了。
	OutcomeBanned Outcome = "BANNED"
	// OutcomeBannedNotWritten：这个操作现在被拒绝，但没有写进撤销文件，gateway-authz 重启之后就不是了。
	OutcomeBannedNotWritten Outcome = "BANNED_NOT_WRITTEN"
	// OutcomeUnknownOperation：422，不认识的操作，多半是名字敲错了。什么都没有变。
	OutcomeUnknownOperation Outcome = "UNKNOWN_OPERATION"
	// OutcomeRefused：400，请求不合格式。什么都没有变。
	OutcomeRefused Outcome = "REQUEST_REFUSED"
	// OutcomeUnknown：不知道。请求可能到了也可能没到，生效没生效不知道。
	OutcomeUnknown Outcome = "UNKNOWN"
)

// State 是服务端说的、这次调用之后的状态。账户命令看 Revoked，封禁命令看 Banned。
type State struct {
	Revoked bool
	Banned  bool
	Changed bool
	Epoch   uint64
}

// Row 是撤销表里的一个账户。
type Row struct {
	AccountID string
	RevokedAt string
	RevokedBy string
	Reason    string
}

// Table 是整张撤销表。
type Table struct {
	Epoch uint64
	Rows  []Row
}

// BanRow 是封禁表里的一个操作。
type BanRow struct {
	OperationID string
	BannedAt    string
	BannedBy    string
	Reason      string
}

// BanTable 是整张封禁表。
type BanTable struct {
	Epoch uint64
	Rows  []BanRow
}

// Result 是一次调用的结果。State 在 REVOKED、LIFTED、REVOKED_NOT_WRITTEN 时有值（读到应答正文时
// LIFT_NOT_WRITTEN 也有），Table 在 LISTED 时有值。Status 是 HTTP 状态码，没有拿到应答时为 0。
// Detail 只在 UNKNOWN 时有值，说的是出了什么事；里面不会有应答正文。
type Result struct {
	Outcome Outcome
	Status  int
	Detail  string
	State   *State
	Table   *Table
	// Bans 在 ListBans 得到 LISTED 时有值。
	Bans *BanTable
}

// Config 说明撤销接口在哪里、怎么连。
type Config struct {
	// Address 是 gateway-authz 的 host:port。
	Address string
	// TLS 出示撤销者的证书，并按名字验证服务端的证书（workloadtls.ClientConfig）。
	TLS *tls.Config
	// Timeout 是一次请求最长多久，必须是正数。
	Timeout time.Duration
}

// Client 对着一个 gateway-authz 的撤销接口发请求。
type Client struct {
	address string
	host    string
	timeout time.Duration
	http    *http.Client
}

// New 构造客户端。它不在这里连接。
func New(config Config) (*Client, error) {
	if host, port, err := net.SplitHostPort(config.Address); err != nil || host == "" || port == "" {
		return nil, fmt.Errorf("revokerclient: address must be host:port, got %q", config.Address)
	}
	if config.TLS == nil || config.TLS.ServerName == "" || len(config.TLS.Certificates) == 0 || config.TLS.RootCAs == nil {
		return nil, errors.New("revokerclient: a TLS configuration with a client certificate, a CA and the server name is required")
	}
	if config.Timeout <= 0 {
		return nil, errors.New("revokerclient: the timeout must be positive")
	}
	return &Client{
		address: config.Address,
		host:    config.TLS.ServerName,
		timeout: config.Timeout,
		http: &http.Client{
			Timeout: config.Timeout,
			// 不用环境里的代理；每次一条新连接；不重试（http.Transport 对幂等请求会在连接复用失败时重发，关掉连接复用就没有这件事）。
			Transport: &http.Transport{TLSClientConfig: config.TLS.Clone(), DisableKeepAlives: true, Proxy: nil},
			// 撤销接口不该把人带到别处：3xx 当作"应答看不懂"，不去那个地址。
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

// 下面几个结构对着 contracts/gatekeeper/openapi.yaml 的 RevocationRequest、RevocationChange、RevocationState、
// RevokedAccount 写；tests/contracts 里有一条测试核对字段。收到的结构里必填的项用指针，为的是分清"没有给"和"给了零值"。

type revocationRequest struct {
	AccountID string `json:"account_id"`
	Revoked   bool   `json:"revoked"`
	Reason    string `json:"reason,omitempty"`
}

type revocationChange struct {
	AccountID       *string `json:"account_id"`
	Revoked         *bool   `json:"revoked"`
	Changed         *bool   `json:"changed"`
	RevocationEpoch *uint64 `json:"revocation_epoch"`
	Error           string  `json:"error,omitempty"`
}

type revocationState struct {
	RevocationEpoch *uint64          `json:"revocation_epoch"`
	RevokedAccounts []revokedAccount `json:"revoked_accounts"`
}

type revokedAccount struct {
	AccountID *string `json:"account_id"`
	RevokedAt *string `json:"revoked_at"`
	RevokedBy *string `json:"revoked_by"`
	Reason    *string `json:"reason"`
}

const (
	errorRevocationNotWritten  = "revocation_in_effect_but_not_written"
	errorRevocationsNotChanged = "revocations_not_changed"
)

// Revoke 撤销一个账户。原因不能为空。请求没有发出去（参数不合格）时返回错误；发出去之后不返回错误，
// 一切都在结局里。
func (c *Client) Revoke(ctx context.Context, account, reason string) (Result, error) {
	if account == "" {
		return Result{}, errors.New("revokerclient: no account given")
	}
	if strings.TrimSpace(reason) == "" {
		return Result{}, errors.New("revokerclient: a revocation needs a reason")
	}
	return c.change(ctx, revocationRequest{AccountID: account, Revoked: true, Reason: reason}), nil
}

// Restore 取消一个账户的撤销。
func (c *Client) Restore(ctx context.Context, account string) (Result, error) {
	if account == "" {
		return Result{}, errors.New("revokerclient: no account given")
	}
	return c.change(ctx, revocationRequest{AccountID: account, Revoked: false}), nil
}

// List 读整张撤销表。
func (c *Client) List(ctx context.Context) Result {
	status, body, err := c.do(ctx, http.MethodGet, Path, nil, func(status int) bool { return status == http.StatusOK })
	if err != nil {
		return unknown(0, err.Error())
	}
	switch status {
	case http.StatusOK:
		var state revocationState
		if err := decodeOne(body, &state); err != nil || state.RevocationEpoch == nil || state.RevokedAccounts == nil {
			return unknown(status, "the answer to the read is not a revocation table")
		}
		table := &Table{Epoch: *state.RevocationEpoch, Rows: make([]Row, 0, len(state.RevokedAccounts))}
		for _, row := range state.RevokedAccounts {
			if row.AccountID == nil || row.RevokedAt == nil || row.RevokedBy == nil || row.Reason == nil {
				return unknown(status, "the answer to the read is not a revocation table")
			}
			table.Rows = append(table.Rows, Row{AccountID: *row.AccountID, RevokedAt: *row.RevokedAt, RevokedBy: *row.RevokedBy, Reason: *row.Reason})
		}
		return Result{Outcome: OutcomeListed, Status: status, Table: table}
	default:
		return c.byStatus(status, OutcomeUnknownAccount)
	}
}

type banState struct {
	RevocationEpoch  *uint64     `json:"revocation_epoch"`
	BannedOperations []bannedRow `json:"banned_operations"`
}

type bannedRow struct {
	OperationID *string `json:"operation_id"`
	BannedAt    *string `json:"banned_at"`
	BannedBy    *string `json:"banned_by"`
	Reason      *string `json:"reason"`
}

// ListBans 读整张封禁表（GET /v1/egress/operation-bans）。
func (c *Client) ListBans(ctx context.Context) Result {
	status, body, err := c.do(ctx, http.MethodGet, OperationBansPath, nil, func(status int) bool { return status == http.StatusOK })
	if err != nil {
		return unknown(0, err.Error())
	}
	if status != http.StatusOK {
		return c.byStatus(status, OutcomeUnknownOperation)
	}
	var state banState
	if err := decodeOne(body, &state); err != nil || state.RevocationEpoch == nil || state.BannedOperations == nil {
		return unknown(status, "the answer to the read is not a ban table")
	}
	table := &BanTable{Epoch: *state.RevocationEpoch, Rows: make([]BanRow, 0, len(state.BannedOperations))}
	for _, row := range state.BannedOperations {
		if row.OperationID == nil || row.BannedAt == nil || row.BannedBy == nil || row.Reason == nil {
			return unknown(status, "the answer to the read is not a ban table")
		}
		table.Rows = append(table.Rows, BanRow{OperationID: *row.OperationID, BannedAt: *row.BannedAt, BannedBy: *row.BannedBy, Reason: *row.Reason})
	}
	return Result{Outcome: OutcomeListed, Status: status, Bans: table}
}

// Ban 封禁一个操作。原因不能为空。请求没有发出去（参数不合格）时返回错误；发出去之后不返回错误。
func (c *Client) Ban(ctx context.Context, operation, reason string) (Result, error) {
	if operation == "" {
		return Result{}, errors.New("revokerclient: no operation given")
	}
	if strings.TrimSpace(reason) == "" {
		return Result{}, errors.New("revokerclient: a ban needs a reason")
	}
	return c.changeBan(ctx, banRequest{OperationID: operation, Banned: true, Reason: reason}), nil
}

// Unban 解除一个操作的封禁。
func (c *Client) Unban(ctx context.Context, operation string) (Result, error) {
	if operation == "" {
		return Result{}, errors.New("revokerclient: no operation given")
	}
	return c.changeBan(ctx, banRequest{OperationID: operation, Banned: false}), nil
}

func (c *Client) change(ctx context.Context, request revocationRequest) Result {
	encoded, err := json.Marshal(request)
	if err != nil {
		return unknown(0, err.Error())
	}
	// 200 和 500 的正文要读；别的状态码只看状态码。
	status, body, err := c.do(ctx, http.MethodPost, Path, encoded, func(status int) bool {
		return status == http.StatusOK || status == http.StatusInternalServerError
	})
	if err != nil {
		return unknown(0, err.Error())
	}
	switch status {
	case http.StatusOK:
		state, ok := understood(body, request)
		if !ok {
			return unknown(status, "the answer does not say what state the account is in")
		}
		outcome := OutcomeLifted
		if request.Revoked {
			outcome = OutcomeRevoked
		}
		return Result{Outcome: outcome, Status: status, State: state}
	case http.StatusInternalServerError:
		var change revocationChange
		if err := decodeOne(body, &change); err == nil {
			switch {
			case request.Revoked && change.Error == errorRevocationNotWritten:
				// 要紧的一种：不要求正文里别的项都在，认得出这个错误名就够了。
				result := Result{Outcome: OutcomeRevokedNotWritten, Status: status}
				if state, ok := understood(body, request); ok {
					result.State = state
				}
				return result
			case !request.Revoked && change.Error == errorRevocationsNotChanged:
				result := Result{Outcome: OutcomeLiftNotWritten, Status: status}
				if state, ok := understood(body, revocationRequest{AccountID: request.AccountID, Revoked: true}); ok {
					result.State = state
				}
				return result
			}
		}
		return unknown(status, "the answer is a server error that this command does not know")
	default:
		return c.byStatus(status, OutcomeUnknownAccount)
	}
}

type banRequest struct {
	OperationID string `json:"operation_id"`
	Banned      bool   `json:"banned"`
	Reason      string `json:"reason,omitempty"`
}

type banChange struct {
	OperationID     *string `json:"operation_id"`
	Banned          *bool   `json:"banned"`
	Changed         *bool   `json:"changed"`
	RevocationEpoch *uint64 `json:"revocation_epoch"`
	Error           string  `json:"error,omitempty"`
}

func (c *Client) changeBan(ctx context.Context, request banRequest) Result {
	encoded, err := json.Marshal(request)
	if err != nil {
		return unknown(0, err.Error())
	}
	status, body, err := c.do(ctx, http.MethodPost, OperationBansPath, encoded, func(status int) bool {
		return status == http.StatusOK || status == http.StatusInternalServerError
	})
	if err != nil {
		return unknown(0, err.Error())
	}
	switch status {
	case http.StatusOK:
		state, ok := understoodBan(body, request)
		if !ok {
			return unknown(status, "the answer does not say what state the operation is in")
		}
		outcome := OutcomeLifted
		if request.Banned {
			outcome = OutcomeBanned
		}
		return Result{Outcome: outcome, Status: status, State: state}
	case http.StatusInternalServerError:
		var change banChange
		if err := decodeOne(body, &change); err == nil {
			switch {
			case request.Banned && change.Error == errorRevocationNotWritten:
				result := Result{Outcome: OutcomeBannedNotWritten, Status: status}
				if state, ok := understoodBan(body, request); ok {
					result.State = state
				}
				return result
			case !request.Banned && change.Error == errorRevocationsNotChanged:
				result := Result{Outcome: OutcomeLiftNotWritten, Status: status}
				if state, ok := understoodBan(body, banRequest{OperationID: request.OperationID, Banned: true}); ok {
					result.State = state
				}
				return result
			}
		}
		return unknown(status, "the answer is a server error that this command does not know")
	default:
		return c.byStatus(status, OutcomeUnknownOperation)
	}
}

// byStatus 归那几个只看状态码的结局；别的状态码是"应答看不懂"，只报状态码。
// unknownSubject 是 422 的结局：撤销命令是不认识的账户，封禁命令是不认识的操作。
func (c *Client) byStatus(status int, unknownSubject Outcome) Result {
	switch status {
	case http.StatusUnauthorized:
		return Result{Outcome: OutcomeNotRevoker, Status: status}
	case http.StatusNotFound:
		return Result{Outcome: OutcomeNoRevoker, Status: status}
	case http.StatusUnprocessableEntity:
		return Result{Outcome: unknownSubject, Status: status}
	case http.StatusBadRequest:
		return Result{Outcome: OutcomeRefused, Status: status}
	}
	return unknown(status, fmt.Sprintf("the answer has the status %d, which this command does not know", status))
}

// understood 读 RevocationChange：账户和撤销与否要与请求的一致，三项必填的都在。
func understood(body []byte, request revocationRequest) (*State, bool) {
	var change revocationChange
	if err := decodeOne(body, &change); err != nil {
		return nil, false
	}
	if change.AccountID == nil || change.Revoked == nil || change.Changed == nil || change.RevocationEpoch == nil || *change.AccountID != request.AccountID {
		return nil, false
	}
	if *change.Revoked != request.Revoked {
		return nil, false
	}
	return &State{Revoked: *change.Revoked, Changed: *change.Changed, Epoch: *change.RevocationEpoch}, true
}

// understoodBan 读一次封禁的应答：操作和是否封禁要与请求的一致，三项必填的都在。
func understoodBan(body []byte, request banRequest) (*State, bool) {
	var change banChange
	if err := decodeOne(body, &change); err != nil {
		return nil, false
	}
	if change.OperationID == nil || change.Banned == nil || change.Changed == nil || change.RevocationEpoch == nil || *change.OperationID != request.OperationID {
		return nil, false
	}
	if *change.Banned != request.Banned {
		return nil, false
	}
	return &State{Banned: *change.Banned, Changed: *change.Changed, Epoch: *change.RevocationEpoch}, true
}

func decodeOne(body []byte, into any) error {
	decoder := json.NewDecoder(bytes.NewReader(body))
	if err := decoder.Decode(into); err != nil {
		return err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return errors.New("unexpected data after the document")
	}
	return nil
}

func unknown(status int, detail string) Result {
	return Result{Outcome: OutcomeUnknown, Status: status, Detail: detail}
}

// do 发一次请求。readBody 说这个状态码的正文要不要读；不读的话 body 为 nil。拿不到应答、读正文时断了、
// 正文过长，都返回错误（"不知道"）。
func (c *Client) do(ctx context.Context, method, path string, payload []byte, readBody func(status int) bool) (int, []byte, error) {
	var reader io.Reader
	if payload != nil {
		reader = bytes.NewReader(payload)
	}
	request, err := http.NewRequestWithContext(ctx, method, "https://"+c.address+path, reader)
	if err != nil {
		return 0, nil, errors.New("the request could not be built")
	}
	request.Host = c.host
	if payload != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	request.Header.Set("Accept", "application/json")
	response, err := c.http.Do(request)
	if err != nil {
		return 0, nil, c.describe(ctx, err)
	}
	defer response.Body.Close()
	if !readBody(response.StatusCode) {
		return response.StatusCode, nil, nil
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maxBody+1))
	if err != nil {
		return 0, nil, c.describe(ctx, err)
	}
	if len(body) > maxBody {
		return 0, nil, errors.New("the answer is longer than this command reads")
	}
	return response.StatusCode, body, nil
}

// describe 说一句没有拿到应答是怎么回事。里面只有地址和错误，没有证书、私钥或应答正文。
func (c *Client) describe(ctx context.Context, err error) error {
	var urlError *url.Error
	if errors.As(err, &urlError) {
		err = urlError.Err
	}
	switch {
	case errors.Is(ctx.Err(), context.Canceled):
		return errors.New("interrupted before an answer came")
	case errors.Is(err, context.DeadlineExceeded), isTimeout(err):
		return fmt.Errorf("no answer from %s within %s", c.address, c.timeout)
	}
	return fmt.Errorf("no answer from %s: %w", c.address, err)
}

func isTimeout(err error) bool {
	var network net.Error
	return errors.As(err, &network) && network.Timeout()
}
