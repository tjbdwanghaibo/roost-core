package account

import "context"

// The transport for Accounts is generated from the interface below.
//
//go:generate go run github.com/tjbdwanghaibo/roost-core/codegen/cmd/servicerpc -dir . -emit transport

// Accounts is the cross-process contract: what ANOTHER process may ask of the
// account service.
//
// The name shares a word with Config.Accounts, which is the versioned store of
// Account records. They are not the same kind of thing and Go keeps them in
// different namespaces — one is this file's exported interface, the other a
// field reached as s.cfg.Accounts — but it is worth saying out loud, because
// the sibling match package renamed its interface to Matchmaker precisely to
// avoid a collision, and that case was a genuine one: there, both names were
// types.
//
// UpsertServer is deliberately not here. Registering a game server, opening
// it, closing it and renaming it are control-plane writes: they change what
// every player can log in to. A game process has no business making them, and
// exposing them on the same bus subject as Login would mean any process that
// can reach the account service can close a server. It belongs with the
// operator surface.
//
// ValidateSession IS here, unlike platform's method of the same name, and the
// difference is not arbitrary: this one takes a context and reads the role,
// because it answers "is this token valid AND does this player still exist on
// this server" — a question about durable state that only the owner has.
// platform's validates a MAC and touches nothing, so it stays local.
//
// 不声明 affinity：账号角色列表按 accountID 竞争，全局名字目录按 name 竞争。
// CreateRole 以 account/server slot 的 insert-only 和名字预留共同保证唯一性。
// 总线调用方必须可信：accountID/gameSID 等由已认证的入口绑定，服务端校验关联关系，
// 不能把调用方自行填写的 accountID 当作身份认证。
//
//roost:rpc service_type=account capability=service.account
type Accounts interface {
	// Login verifies a channel identity and returns the account it has in
	// identity.Game, creating it on first sight. The channel is asked; the
	// account id is never read from the request.
	//
	// 账号号按游戏分开（见 identity_accounts.go）：同一个人在每个游戏里是不同的账号号。identity.Game
	// 必须在 account.games 里，空时取缺省游戏，没有缺省游戏答 ErrGameInvalid。返回的账号不带身份键，别的游戏的账号号
	// 不经任何总线接口交出。渠道在 Verified.CredentialVersion 里给了凭证版本、且与身份上存的不同（之前存过）时，这次
	// 登录把这个人的游戏账号 token 代数加一（与 RevokeGameTokens 同一个计数，所有游戏一起）；被封的人登录照样被拒，
	// 版本变化照样记下。
	Login(ctx context.Context, identity Identity) (account Account, err error)

	// CreateRole starts or resumes one durable role plan for an account/server.
	// Same-name retries share its ID, including a lost success response;
	// a different name cannot consume a second role allowance.
	CreateRole(ctx context.Context, accountID string, serverID int32, name string) (role Role, err error)

	// SelectRole mints a session for a role the account owns. Ownership is
	// checked against the stored role; the trusted caller supplies accountID.
	SelectRole(ctx context.Context, accountID string, playerID int64) (session Session, err error)

	// ValidateSession checks a session token and returns the role it belongs
	// to.
	ValidateSession(ctx context.Context, playerID int64, token string) (role Role, err error)

	// UpdateProfile replaces a role's opaque profile blob. The account id is
	// required, so a caller cannot write another account's role.
	UpdateProfile(ctx context.Context, accountID string, playerID int64, profile []byte) (role Role, err error)

	// MarkLogout records a logout time. The account id is required for the
	// same reason.
	MarkLogout(ctx context.Context, accountID string, playerID int64) (err error)

	// GetServer returns one game server's record, merge fields included
	// (ErrServerInvalid when there is none). It is read-only and the record is
	// public listing information, so it needs no caller identity. A game
	// process asks it at start-up whether its own server was merged away
	// (wiring/account ServingGuardMod).
	GetServer(ctx context.Context, serverID int32) (server GameServer, err error)

	// ListServers 返回登记过的全部区服记录，按服号升序，至多 MaxServers 条（到了上限 UpsertServer 拒绝
	// 登记新的服号，所以这里从不截断）。只读；区服记录是登录前就公开的列表信息，不需要调用方身份。
	// 登录入口与清单服务（manifest）用它知道“有哪些服”；连接地址、负载与推荐不在 account 里。
	// 索引与记录的一致性见 servers.go。
	ListServers(ctx context.Context) (servers []GameServer, err error)

	// RoleOnServer 返回 accountID 在 serverID 上的角色（一个账号在一个服至多一个）；只读。没有角色、角色还
	// 没发布、角色已经换到别的服，都答 ErrRoleMissing（各种 slot 状态的回答见 Service.RoleOnServer）。
	// 登录入口用它告诉客户端“你在这个服上的角色是谁”：换设备、重装之后客户端不知道自己的 player_id，
	// 拿另一个名字 CreateRole 只会得到 ErrRoleLimit。信任模型与 SelectRole 相同：可信调用方提供 accountID。
	// 没有“列出账号的全部角色 / 全部区服”：存储是键值的，没有扫描；区服清单由登录入口的配置给出。
	RoleOnServer(ctx context.Context, accountID string, serverID int32) (role Role, err error)

	// 区服入口登记（presence.go）：game 进程定期上报本服的连接地址与负载，account 放进带过期的
	// 登记表；登录入口读它给清单配地址。登记是易失的事实，不是区服记录（UpsertServer 仍在运维面上）。

	// ReportServerPresence 登记或续期一个服的入口条目，ttlSeconds 秒之内有效（1..MaxPresenceTTLSeconds）；不成样子的
	// 条目、超范围的期限、表满时的新服号以 ErrRangeInvalid 拒绝。调用方是 game 进程（login 模块的 manager）。
	ReportServerPresence(ctx context.Context, presence ServerPresence, ttlSeconds int64) (err error)

	// WithdrawServerPresence 保留给旧式登记表。标准部署拒绝无主撤销；Game 停机要用 WithdrawOwnedServerPresence。
	WithdrawServerPresence(ctx context.Context, serverID int32) (err error)

	// WithdrawOwnedServerPresence 只撤销本进程拥有的登记，旧实例迟到的 Stop 不能摘除新入口。
	WithdrawOwnedServerPresence(ctx context.Context, serverID int32, owner string) (err error)

	// QueryPopulation 供可信入口按配置选择周期样本或实时读数。游戏从已验证的账号票据取得；
	// boundSIDs 按角色绑定服查，servingSIDs 按实际承载服查，对端未返回的实时样本不是零。
	QueryPopulation(ctx context.Context, game string, boundSIDs []int32, servingSIDs []int32, mode string) (view PopulationView, err error)

	// ListServerPresence 返回没过期的入口条目，按服号升序，至多 MaxServers 条。只读、不需要调用方身份。
	ListServerPresence(ctx context.Context) (presences []ServerPresence, err error)

	// 票据（tickets.go、enter.go）：客户端手里的短期凭证全部由 account 签发、由 account 校验，登录入口、
	// Gate、game 都不持有密钥。账号票据在登录之后签发；进服票据在选定一个服之后签发，握手时出示。
	// 这条“握手时按账号解析角色”的路与 CreateRole / SelectRole / ValidateSession（入口自己选角）并存。

	// IssueAccountTicket 给 accountID 签一张账号票据（at2，绑定账号所属的游戏，寿命 account.ticket_ttl）。可信调用方在
	// Login 之后给出 accountID。只读；账号不存在、被封时拒绝。
	IssueAccountTicket(ctx context.Context, accountID string) (ticket AccountTicket, err error)

	// ValidateAccountTicket 校验账号票据并返回它绑定的账号（带游戏、不带身份键）。无效的票据一律 ErrSessionInvalid；
	// 账号不在或被封时 ErrAccountMissing / ErrIdentityDenied。只读。
	ValidateAccountTicket(ctx context.Context, ticket string) (account Account, err error)

	// IssueEnterTicket 给 accountID 签一张进 serverID 的票据（只绑定账号、服与过期时刻，寿命
	// account.session_ttl）。可信调用方提供 accountID，信任模型同 SelectRole。只读；账号不存在、被封、
	// 服没登记时拒绝。
	IssueEnterTicket(ctx context.Context, accountID string, serverID int32) (ticket EnterTicket, err error)

	// EnterServer 凭进服票据返回账号在那个服上的角色；没有就新建“账号 ↔ 玩家号”的映射（不带名字），
	// 并记一次登录。它会写。调用方是握手的认证器。票据无效一律 ErrSessionInvalid。
	// 同一张票据重放或并发只会有一个映射。
	EnterServer(ctx context.Context, ticket string) (entry ServerEntry, err error)

	// 游戏账号 token（见 game_token.go）：开房间类游戏的大厅凭它认“哪个账号、玩哪个游戏”。
	// 签发与校验都在 account，大厅不持有密钥、不自己验签。

	// IssueGameToken 凭账号票据给它的账号签一张 game 的游戏账号 token（gt2，寿命 account.games.<game>.token_ttl）。
	// 只读。账号只取自票据：票据无效 ErrSessionInvalid；账号不在、被封 ErrAccountMissing / ErrIdentityDenied；
	// game 不在 account.games 里、或不是票据的游戏 ErrGameInvalid（只给票据自己的游戏刷新）。
	IssueGameToken(ctx context.Context, accountTicket string, game string) (token GameToken, err error)

	// ValidateGameToken 校验一张游戏账号 token，返回账号、游戏与过期时刻。只读。token 无效（过期、被改、
	// 拿别的票据冒充、已被 RevokeGameTokens 吊销）一律 ErrSessionInvalid；游戏已经不在 account.games 里 ErrGameInvalid；
	// 账号不在、被封 ErrAccountMissing / ErrIdentityDenied（封号当场生效）。它不核对调用方的游戏：调用方用 GameAccount.RequireGame。
	ValidateGameToken(ctx context.Context, token string) (account GameAccount, err error)

	// RevokeGameTokens 吊销 accountID 所属的人在此之前签发的全部游戏账号 token（身份上的代数加一并落库，所有游戏一起），返回新的代数；
	// 之后签发的照常可用，封号状态与别的票据不受影响。账号不存在 ErrAccountMissing。调用方是运维（accountctl）与
	// 需要当场吊销的那一方（报告泄露、换绑；改密码由登录时的凭证版本自动加一，见 Login）；可信调用方提供 accountID，信任模型同 SelectRole。在总线上：它只会让
	// token 失效，不会放进任何人。
	RevokeGameTokens(ctx context.Context, accountID string) (generation uint64, err error)

	// ListServices 返回 account.services（services.go），按服务名升序；没有配置时为空（单一 game 服务的工程）。
	// 只读、不需要调用方身份。登录入口用它按服务列出清单。
	ListServices(ctx context.Context) (services []ServiceSpec, err error)

	// 单个角色换服（transfer.go）。四个接口都在总线上：发起与提交的是源服的 game 进程（它知道自己什么
	// 时候停写、卸载完），冷准入时任何 game 进程都要读绑定。它们改的是一个角色自己的绑定，不是
	// UpsertServer / MergeServer 那样改变所有玩家能登录到哪里的控制面写；调用方可信的前提与本接口其余
	// 方法相同。运维的人工兜底走 accountctl（Admin.CommitRoleTransferWithNote）。

	// RoleBinding returns where a role is bound right now: its server, the
	// server that serves it, the bind epoch, the transfer seq, and the
	// transfer in flight or last settled. Read-only.
	RoleBinding(ctx context.Context, playerID int64) (binding RoleBinding, err error)

	// BeginRoleTransfer records a transfer of the role to request.To and
	// holds the account's slot there. The role stays bound to, and playable
	// on, its current server until CommitRoleTransfer. Idempotent per
	// request.ID. The request presents the bind epoch and the transfer seq
	// the caller read (RoleBinding); once any transfer was begun or aborted
	// after that read it is stale, so a replayed Begin cannot revive a
	// transfer that was aborted. A refusal with ErrTransferStale or
	// ErrTransferInProgress carries the current binding — also when this
	// transfer was aborted or committed while Begin was placing the hold.
	BeginRoleTransfer(ctx context.Context, playerID int64, request TransferRequest) (binding RoleBinding, err error)

	// CommitRoleTransfer rebinds the role to the transfer's target and bumps
	// its bind epoch. The caller guarantees the source no longer writes the
	// player. Idempotent per transferID; ErrTransferStale (with the current
	// binding) when that transfer was aborted or is not the one in flight.
	// 过了期限（RoleTransfer.DeadlineUnix）的提交也答 ErrTransferStale，并把这一次换服当场记为已中止。
	CommitRoleTransfer(ctx context.Context, playerID int64, transferID string) (binding RoleBinding, err error)

	// AbortRoleTransfer abandons a transfer: the role stays on its server,
	// the hold is released, and the id can neither commit nor begin again.
	// Every recorded abort advances the transfer seq, so no Begin sent
	// before it can be accepted afterwards. Idempotent per transferID;
	// ErrTransferStale (with the committed binding) when that transfer
	// already committed.
	AbortRoleTransfer(ctx context.Context, playerID int64, transferID string, reason string) (binding RoleBinding, err error)

	// ListRoleTransfers 列出在途的换服（见 transfer_index.go），按期限从早到晚，至多 MaxListedTransfers 条；
	// fromServerID 非 0 时只列从那个服发起的。每条是角色当前的绑定（Transfer 非空）。只读。源服的 rehome 模块
	// 起服与之后定期用它把自己受理过、没做完的换服接着做；角色存储没有索引时答 ErrNoTransferIndex（不带业务码）。
	ListRoleTransfers(ctx context.Context, fromServerID int32) (bindings []RoleBinding, err error)

	// RoleBindingsAway 回答 playerIDs（至多 MaxBindingBatch 个）里哪些角色此刻不由 serverID 承载，返回它们的绑定；
	// 由它承载的、不存在的不返回。只读。game 进程起服时用它核对本服库里的玩家：被绑到别处的那份档是换服
	// 提交之后、删源库之前崩溃留下的旧档。
	RoleBindingsAway(ctx context.Context, serverID int32, playerIDs []int64) (bindings []RoleBinding, err error)
}

var _ Accounts = (*Service)(nil)
