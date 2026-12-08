using System;
using System.Collections.Generic;
using System.IO;
using System.Net.Http;
using System.Net.Http.Headers;
using System.Text;
using System.Threading;
using System.Threading.Tasks;

namespace Roost.Client.Relay
{
    /// <summary>向 lobby 要的 relay 接入方式：Tcp 给 host:port，Ws 给 ws:// / wss:// URL（RelayClientOptions.Transport 选连哪种）。</summary>
    public enum RelayTransport { Tcp, Ws }

    public static class DeliveryPolicy
    {
        public const string Session = "session", Recoverable = "recoverable";
        internal static string? Wire(string? value) => string.IsNullOrEmpty(value) ? null : value == Session || value == Recoverable ? value : throw new ArgumentException("Unknown delivery policy.");
    }

    /// <summary>房主设置的房间状态。</summary>
    public enum RoomState { Open, Started }

    /// <summary>lobby 返回的房间（docs/networking/lobby.md §2 的 room）。</summary>
    public sealed class RoomInfo
    {
        public string Id { get; internal set; } = "";
        public string Game { get; internal set; } = "";
        public string Mode { get; internal set; } = "";
        public string Name { get; internal set; } = "";
        /// <summary>人数上限，含房主。</summary>
        public int MaxMembers { get; internal set; }
        /// <summary>占着席位的人数（在线、预留期内与房主）。</summary>
        public int Members { get; internal set; }
        public bool HasPassword { get; internal set; }
        public RoomState State { get; internal set; }
        public string Host { get; internal set; } = "";
        public ulong HostEpoch { get; internal set; }
        public string Delivery { get; internal set; } = "";
        public string Incarnation { get; internal set; } = "";
        public ulong Generation { get; internal set; }
        /// <summary>建房时写的自定义属性（JSON 原文），lobby 不解析；没有时为 null。</summary>
        public string? AttrsJson { get; internal set; }
        public long CreatedAtUnix { get; internal set; }

        internal static RoomInfo From(JsonObject? json)
        {
            if (json == null) throw new InvalidDataException("Lobby reply has no room.");
            return new RoomInfo
            {
                Id = json.String("id") ?? "", Game = json.String("game") ?? "", Mode = json.String("mode") ?? "",
                Name = json.String("name") ?? "", MaxMembers = (int)json.Long("max_members"), Members = (int)json.Long("members"),
                HasPassword = json.Bool("has_password"), State = json.String("state") == "started" ? RoomState.Started : RoomState.Open,
                Host = json.String("host") ?? "", HostEpoch = json.ULong("host_epoch"), AttrsJson = json.RawValue("attrs"),
                CreatedAtUnix = json.Long("created_at_unix"), Delivery = RoomTicket.StringField(json, "delivery"),
                Incarnation = RoomTicket.StringField(json, "incarnation"), Generation = RoomTicket.GenerationField(json),
            };
        }
    }

    /// <summary>建房、加入的答复：房间、relay 地址与 relay 令牌。令牌寿命很短（缺省 30s），只用来建立连接。</summary>
    public sealed class RoomTicket
    {
        public RoomInfo Room { get; }
        /// <summary>tcp 时是 host:port，ws 时是完整的 ws:// / wss:// URL。</summary>
        public string RelayAddr { get; }
        public string Token { get; }
        /// <summary>普通房票据的 SH1 广告；收到本连接的 Accept 后才能使用短头。</summary>
        public bool ShortHeader { get; }
        /// <summary>relay 令牌的过期时刻（Unix 秒）。</summary>
        public long ExpiresAt { get; }
        public string Delivery { get; }
        public string Incarnation { get; }
        public ulong Generation { get; }
        public RoomTicket(RoomInfo room, string relayAddr, string token, long expiresAt)
        {
            Room = room; RelayAddr = relayAddr; Token = token; ExpiresAt = expiresAt;
            Delivery = room.Delivery; Generation = room.Generation; Incarnation = room.Incarnation;
        }
        public RoomTicket(RoomInfo room, string relayAddr, string token, long expiresAt, string delivery, ulong generation, string incarnation)
            : this(room, relayAddr, token, expiresAt, delivery, generation, incarnation, false) { }
        public RoomTicket(RoomInfo room, string relayAddr, string token, long expiresAt, string delivery, ulong generation, string incarnation, bool shortHeader)
            : this(room, relayAddr, token, expiresAt)
        { ShortHeader = shortHeader && delivery == ""; Delivery = delivery; Generation = generation; Incarnation = incarnation; }

        internal static string StringField(JsonObject json, string key) => !json.Values.TryGetValue(key, out var v) ? "" : v as string ?? throw new InvalidDataException("Invalid ticket " + key);
        internal static ulong GenerationField(JsonObject json) => json.Values.TryGetValue("generation", out var v) ? DeliveryCodec.Decimal64(v) : 0;

        internal string HandshakeToken()
        {
            if (string.IsNullOrEmpty(Token) || Token.Length <= 4 || Token.IndexOf('\r') >= 0 || Token.IndexOf('\n') >= 0 ||
                (Room.Delivery != "" && Room.Delivery != Delivery) || (Room.Incarnation != "" && Room.Incarnation != Incarnation) ||
                (Room.Generation != 0 && Room.Generation != Generation)) throw new ArgumentException("Invalid relay ticket.");
            if (Delivery == "" && Generation == 0 && Incarnation == "" && Token.StartsWith("rt1.", StringComparison.Ordinal)) return Token;
            // 会话房不跨 relay 接管，代次只能是 1；可接管房的代次从 1 起、每次接管加 1。
            if (!string.IsNullOrEmpty(Room.Id) && (Delivery == DeliveryPolicy.Recoverable ? Generation != 0 : Delivery == DeliveryPolicy.Session && Generation == 1) && !string.IsNullOrEmpty(Incarnation)
                && Token.StartsWith("rt2.", StringComparison.Ordinal)) return "DL1\n" + Token;
            throw new ArgumentException("Relay token version and delivery context do not match.");
        }
    }

    public sealed class CreateRoomRequest
    {
        public string Game { get; set; } = "";
        public string Mode { get; set; } = "";
        /// <summary>含房主；0 取 lobby 对这个游戏的上限。</summary>
        public int MaxMembers { get; set; }
        public string? Name { get; set; }
        public string? Password { get; set; }
        /// <summary>自定义属性（JSON 原文，不超过 1KB）。</summary>
        public string? AttrsJson { get; set; }
        public string Delivery { get; set; } = "";
        public RelayTransport Transport { get; set; } = RelayTransport.Tcp;
    }

    /// <summary>加入请求。对已在房间里的人是幂等的（不再查密码、人数和“已开始”），断线重连就走这一条。</summary>
    public sealed class JoinRoomRequest
    {
        public string Delivery { get; set; } = "";
        public string Game { get; set; } = "";
        public string? Password { get; set; }
        public RelayTransport Transport { get; set; } = RelayTransport.Tcp;
    }

    /// <summary>改状态请求，只有当前房主能调；State 与 AttrsJson 至少写一个。</summary>
    public sealed class SetRoomStateRequest
    {
        public string Game { get; set; } = "";
        public RoomState? State { get; set; }
        public string? AttrsJson { get; set; }
    }

    /// <summary>lobby 的错误名（答复的 error 字段）。</summary>
    public enum LobbyErrorCode
    {
        /// <summary>答复不是 lobby 的 JSON（前置代理的错误页），或是本 SDK 还不认识的错误名。</summary>
        Unknown,
        BadRequest, Unauthorized, GameNotServed, NotHost, WrongPassword, RoomNotFound, RoomFull, RoomStarted,
        TransportUnavailable, TooLarge, NoRelay, Unavailable,
        /// <summary>403：被房主踢出过这个房间（lobby 的被踢名单）。</summary>
        Kicked,
        DeliveryMismatch, RecoveryOnly,
    }

    /// <summary>lobby 答的非 200。</summary>
    public sealed class LobbyException : Exception
    {
        private static readonly Dictionary<string, LobbyErrorCode> Codes = new Dictionary<string, LobbyErrorCode>(StringComparer.Ordinal)
        {
            ["bad_request"] = LobbyErrorCode.BadRequest, ["unauthorized"] = LobbyErrorCode.Unauthorized,
            ["game_not_served"] = LobbyErrorCode.GameNotServed, ["not_host"] = LobbyErrorCode.NotHost,
            ["wrong_password"] = LobbyErrorCode.WrongPassword, ["room_not_found"] = LobbyErrorCode.RoomNotFound,
            ["room_full"] = LobbyErrorCode.RoomFull, ["room_started"] = LobbyErrorCode.RoomStarted,
            ["transport_unavailable"] = LobbyErrorCode.TransportUnavailable, ["too_large"] = LobbyErrorCode.TooLarge,
            ["no_relay"] = LobbyErrorCode.NoRelay, ["unavailable"] = LobbyErrorCode.Unavailable,
            ["kicked"] = LobbyErrorCode.Kicked, ["delivery_mismatch"] = LobbyErrorCode.DeliveryMismatch, ["recovery_only"] = LobbyErrorCode.RecoveryOnly,
        };

        /// <summary>HTTP 状态码。</summary>
        public int Status { get; }
        /// <summary>答复里的错误名原文；不是 lobby 的 JSON 时为 null。</summary>
        public string? ErrorName { get; }
        public LobbyErrorCode Code { get; }
        /// <summary>值得稍后重试：5xx（依赖不可达、没有 relay）。</summary>
        public bool IsTemporary => Status >= 500;

        public LobbyException(int status, string? errorName, string message)
            : base(errorName == null ? $"lobby: HTTP {status}: {message}" : $"lobby: {errorName} (HTTP {status}): {message}")
        {
            Status = status; ErrorName = errorName;
            Code = errorName != null && Codes.TryGetValue(errorName, out var code) ? code : LobbyErrorCode.Unknown;
        }
    }

    /// <summary>lobby 的一个 HTTP 答复：状态码与 UTF-8 正文（非 200 时正文是 lobby 的错误 JSON，或前置代理的错误页）。</summary>
    public sealed class LobbyHttpResponse
    {
        public int Status { get; }
        public string Body { get; }
        public LobbyHttpResponse(int status, string body) { Status = status; Body = body ?? ""; }
    }

    /// <summary>
    /// LobbyClient 发 HTTP 请求的方式。缺省 <see cref="HttpClientLobbyHttp"/>（HttpClient）；
    /// Unity WebGL 上 HttpClient 自带的网络用不了，用 UnityWebRequest 实现它、返回的任务在主线程上完成（Unity 包的
    /// UnityWebRequestLobbyHttp；RoostPlatform.CreateLobby 在 WebGL 上用它）。
    ///
    /// 约定：method 是 GET / POST；bearer 是游戏账号 token（Authorization: Bearer）；jsonBody 不为 null 时以 application/json
    /// 发出。4xx / 5xx 照常返回答复（LobbyClient 要读 lobby 的错误 JSON），只有连不上等网络错误抛异常。
    /// </summary>
    public interface ILobbyHttp
    {
        Task<LobbyHttpResponse> SendAsync(string method, string url, string bearer, string? jsonBody, CancellationToken cancellation);
    }

    /// <summary>用 HttpClient 发（缺省；编辑器、桌面、移动端）。</summary>
    public sealed class HttpClientLobbyHttp : ILobbyHttp
    {
        private readonly HttpClient http;

        /// <param name="http">null 时新建一个 HttpClient。</param>
        public HttpClientLobbyHttp(HttpClient? http = null) { this.http = http ?? new HttpClient(); }

        public async Task<LobbyHttpResponse> SendAsync(string method, string url, string bearer, string? jsonBody, CancellationToken cancellation)
        {
            using var request = new HttpRequestMessage(new HttpMethod(method), url);
            request.Headers.Authorization = new AuthenticationHeaderValue("Bearer", bearer);
            if (jsonBody != null) request.Content = new StringContent(jsonBody, Encoding.UTF8, "application/json");
            using var response = await http.SendAsync(request, cancellation).ConfigureAwait(false);
            return new LobbyHttpResponse((int)response.StatusCode, await response.Content.ReadAsStringAsync().ConfigureAwait(false));
        }
    }

    /// <summary>
    /// lobby 的 HTTP 客户端（docs/networking/lobby.md §2）。每个请求带 Authorization: Bearer gt2...（游戏账号 token）；
    /// 请求的 game 必须等于 token 里的游戏。线程安全。
    ///
    /// pumpDriven（与 RelayClientOptions.PumpDriven 一起打开，Unity WebGL 必开）：每次等待之后回到调用者的上下文
    /// （ConfigureAwait(true)），不把续行排进线程池；缺省 false，等待之后在线程池上继续（与以前相同）。
    /// </summary>
    public sealed class LobbyClient
    {
        private readonly string baseUrl;
        private readonly Func<CancellationToken, Task<string>> gameToken;
        private readonly ILobbyHttp http;
        private readonly bool pumpDriven;

        /// <param name="baseUrl">lobby 的根地址，例如 https://lobby.example.com。</param>
        /// <param name="gameToken">每个请求取一次 gt2；gt2 有寿命，长时间运行的客户端在这里换新的。</param>
        /// <param name="http">null 时新建一个 HttpClient。</param>
        public LobbyClient(string baseUrl, Func<CancellationToken, Task<string>> gameToken, HttpClient? http = null)
            : this(baseUrl, gameToken, new HttpClientLobbyHttp(http)) { }

        public LobbyClient(string baseUrl, string gameToken, HttpClient? http = null)
            : this(baseUrl, _ => Task.FromResult(gameToken), http) { }

        /// <param name="http">发请求的方式；Unity WebGL 上用 UnityWebRequest 实现。</param>
        /// <param name="pumpDriven">见类说明；RelayClientOptions.PumpDriven 为 true 时这里也要为 true（RelayClient 构造时检查）。</param>
        public LobbyClient(string baseUrl, Func<CancellationToken, Task<string>> gameToken, ILobbyHttp http, bool pumpDriven = false)
        {
            this.baseUrl = (baseUrl ?? throw new ArgumentNullException(nameof(baseUrl))).TrimEnd('/');
            this.gameToken = gameToken ?? throw new ArgumentNullException(nameof(gameToken));
            this.http = http ?? throw new ArgumentNullException(nameof(http));
            this.pumpDriven = pumpDriven;
        }

        public LobbyClient(string baseUrl, string gameToken, ILobbyHttp http, bool pumpDriven = false)
            : this(baseUrl, _ => Task.FromResult(gameToken), http, pumpDriven) { }

        /// <summary>构造时的 pumpDriven。</summary>
        public bool PumpDriven => pumpDriven;

        /// <summary>建房，调用者是房主。拿到的 RoomTicket 交给 RelayClient.ConnectAsync。</summary>
        public async Task<RoomTicket> CreateRoomAsync(CreateRoomRequest request, CancellationToken cancellation = default)
        {
            var body = MiniJson.WriteObject(new Dictionary<string, object?>
            {
                ["game"] = request.Game, ["mode"] = request.Mode, ["max_members"] = request.MaxMembers == 0 ? (object?)null : request.MaxMembers,
                ["name"] = request.Name, ["password"] = request.Password, ["delivery"] = DeliveryPolicy.Wire(request.Delivery),
                ["attrs"] = request.AttrsJson == null ? null : new RawJson(request.AttrsJson), ["transport"] = TransportName(request.Transport),
            });
            return Ticket(await CallAsync("POST", "/rooms", body, cancellation).ConfigureAwait(pumpDriven), request.Delivery);
        }

        /// <summary>列出 game / mode 下可加入的房间（未满、未开始、未过期、房主已连上 relay），新建的在前。limit 为 0 取 lobby 的缺省。</summary>
        public async Task<IReadOnlyList<RoomInfo>> ListRoomsAsync(string game, string mode, int limit = 0, CancellationToken cancellation = default)
        {
            var path = "/rooms?game=" + Uri.EscapeDataString(game) + "&mode=" + Uri.EscapeDataString(mode) + (limit > 0 ? "&limit=" + limit : "");
            var reply = await CallAsync("GET", path, null, cancellation).ConfigureAwait(pumpDriven);
            var rooms = new List<RoomInfo>();
            foreach (var item in reply.Array("rooms") ?? new List<object?>()) rooms.Add(RoomInfo.From(item as JsonObject));
            return rooms;
        }

        /// <summary>加入房间，或给已在房间里的人（含房主）重新签一张 relay 令牌。</summary>
        public async Task<RoomTicket> JoinRoomAsync(string roomId, JoinRoomRequest request, CancellationToken cancellation = default)
        {
            var body = MiniJson.WriteObject(new Dictionary<string, object?>
            {
                ["game"] = request.Game, ["password"] = request.Password, ["transport"] = TransportName(request.Transport), ["delivery"] = DeliveryPolicy.Wire(request.Delivery),
            });
            return Ticket(await CallAsync("POST", RoomPath(roomId, "join"), body, cancellation).ConfigureAwait(pumpDriven), request.Delivery);
        }

        /// <summary>离开房间：让出席位，lobby 再让 relay 断开这个账号（Closed{left}）。房主离开由 relay 走换 host。</summary>
        public async Task<RoomInfo> LeaveRoomAsync(string roomId, string game, CancellationToken cancellation = default)
        {
            var body = MiniJson.WriteObject(new Dictionary<string, object?> { ["game"] = game });
            return RoomInfo.From((await CallAsync("POST", RoomPath(roomId, "leave"), body, cancellation).ConfigureAwait(pumpDriven)).Object("room"));
        }

        /// <summary>改房间状态或自定义属性，只有当前房主能调（否则 LobbyErrorCode.NotHost）。</summary>
        public async Task<RoomInfo> SetRoomStateAsync(string roomId, SetRoomStateRequest request, CancellationToken cancellation = default)
        {
            var body = MiniJson.WriteObject(new Dictionary<string, object?>
            {
                ["game"] = request.Game, ["state"] = request.State == null ? null : (request.State == RoomState.Started ? "started" : "open"),
                ["attrs"] = request.AttrsJson == null ? null : new RawJson(request.AttrsJson),
            });
            return RoomInfo.From((await CallAsync("POST", RoomPath(roomId, "state"), body, cancellation).ConfigureAwait(pumpDriven)).Object("room"));
        }

        private static string RoomPath(string roomId, string action) => "/rooms/" + Uri.EscapeDataString(roomId) + "/" + action;

        private static string TransportName(RelayTransport transport) => transport == RelayTransport.Ws ? "ws" : "tcp";

        private static RoomTicket Ticket(JsonObject reply, string requested)
        {
            var room = RoomInfo.From(reply.Object("room"));
            string delivery = reply.Values.ContainsKey("delivery") ? RoomTicket.StringField(reply, "delivery") : room.Delivery;
            ulong generation = reply.Values.ContainsKey("generation") ? RoomTicket.GenerationField(reply) : room.Generation;
            string incarnation = reply.Values.ContainsKey("incarnation") ? RoomTicket.StringField(reply, "incarnation") : room.Incarnation;
            if (delivery != (requested ?? "") || (room.Delivery != "" && room.Delivery != delivery) ||
                (room.Generation != 0 && room.Generation != generation) || (room.Incarnation != "" && room.Incarnation != incarnation))
                throw TicketMismatch.New("Lobby returned a different delivery context.");
            var ticket = new RoomTicket(room, reply.String("relay_addr") ?? "", reply.String("token") ?? "", reply.Long("expires_at"), delivery, generation, incarnation, reply.Bool("short_header"));
            try { ticket.HandshakeToken(); }
            catch (ArgumentException e) { throw TicketMismatch.New("Invalid lobby ticket.", e); }
            return ticket;
        }

        /// <summary>发一个请求：带上 gt2；200 解成 JSON 对象，其余答复换成 LobbyException。</summary>
        private async Task<JsonObject> CallAsync(string method, string path, string? body, CancellationToken cancellation)
        {
            var token = await gameToken(cancellation).ConfigureAwait(pumpDriven);
            var response = await http.SendAsync(method, baseUrl + path, token, body, cancellation).ConfigureAwait(pumpDriven)
                ?? throw new InvalidOperationException("ILobbyHttp.SendAsync returned null.");
            var text = response.Body;
            int status = response.Status;
            if (status != 200)
            {
                JsonObject? error = null;
                try { error = MiniJson.Parse(text) as JsonObject; } catch (InvalidDataException) { }
                var name = error?.String("error");
                if (string.IsNullOrEmpty(name)) throw new LobbyException(status, null, text.Trim());
                throw new LobbyException(status, name, error!.String("message") ?? "");
            }
            return MiniJson.Parse(text) as JsonObject ?? throw new InvalidDataException("Lobby reply is not a JSON object.");
        }
    }
}
