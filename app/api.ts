export type Flow = {
  id: number;
  commit_seq: number;
  method: string;
  scheme: string;
  host: string;
  path: string;
  status: number;
  protocol: string;
  content_type: string;
  req_size: number;
  res_size: number;
  duration_ms: number;
  is_sse: boolean;
  sse_event_count: number;
  is_websocket?: boolean;
  ws_frame_count?: number;
  created_at: string;
  matched_rules?: { group: string; action: string; line?: number }[];
};
export type Headers = Record<string, string[]>;
export type Detail = Flow & {
  request_headers?: Headers;
  response_headers?: Headers;
  request_trailers?: Headers;
  response_trailers?: Headers;
  upstream_protocol?: string;
  capture_active?: boolean;
  headers_ms?: number;
  timing?: {
    upstream_headers_at_ms?: number;
    first_body_byte_ms?: number;
    first_downstream_write_at_ms?: number;
    first_downstream_flush_at_ms?: number;
    rule_delay_ms?: number;
    end_reason?: string;
  };
  stream_progress?: {
    first_sse_event_ms?: number;
    first_sse_comment_ms?: number;
    last_activity_ms?: number;
    sse_comment_count?: number;
  };
  error?: string;
  request_body: { captured_size: number; truncated: boolean };
  sse_events?: { offset_ms: number; event: string; id?: string; data: string }[];
};
export type Status = {
  pid: number;
  paused: boolean;
  api_addr: string;
  proxy_addr: string;
  ca_cert_path: string;
  capture_count: number;
  dropped_flows: number;
  upstream: string;
  upstream_kind: string;
  verge_state: string;
};
export type Page = { flows: Flow[]; commit_seq: number; next_cursor?: number };
export type Preview = {
  data: string;
  encoding: string;
  offset: number;
  next_offset: number;
  has_more: boolean;
  truncated: boolean;
  decode_error?: string;
};
export type Filter = Record<string, string>;
type Update = { kind: string; seq: number; flow?: Flow; flowId?: number; total?: number };

export function parseFilter(input: string): Filter {
  const filters: Filter = {};
  const words: string[] = [];
  for (const word of input.trim().split(/\s+/)) {
    const field = /^(host|path|method|status):(.+)$/.exec(word);
    if (field) filters[field[1]] = field[2];
    else if (word) words.push(word);
  }
  if (words.length) filters.keyword = words.join(" ");
  return filters;
}

export function query(filters: Record<string, string | number>): string {
  return Object.entries(filters)
    .map(([key, value]) => encodeURIComponent(key) + "=" + encodeURIComponent(value))
    .join("&");
}

export class Client {
  private address: string;
  constructor(address: string, private credential: string) {
    this.address = address.replace(/^http:\/\//, "");
    const match = /^127\.0\.0\.1:([1-9]\d{0,4})$/.exec(this.address);
    if (!match || Number(match[1]) > 65535 || !/^[a-f\d]{64}$/i.test(credential)) {
      throw new Error("守护进程的地址或连接令牌无效");
    }
  }

  async request(path: string, signal?: AbortSignal, method = "GET", data?: unknown): Promise<Response> {
    const response = await fetch("http://" + this.address + path, {
      method, signal, redirect: "error",
      headers: { "X-Tap-Token": this.credential, ...(data === undefined ? {} : { "Content-Type": "application/json" }) },
      body: data === undefined ? undefined : JSON.stringify(data),
    });
    if (!response.ok) throw new Error((await response.text()).trim() || "请求失败（" + response.status + "）");
    return response;
  }

  async json<T>(path: string, signal?: AbortSignal): Promise<T> {
    return await (await this.request(path, signal)).json() as T;
  }

  async write<T>(path: string, method: string, data?: unknown): Promise<T> {
    const response = await this.request(path, undefined, method, data);
    return (response.status === 204 ? undefined : await response.json()) as T;
  }

  async events(after: number, filter: Filter, signal: AbortSignal, onUpdate: (update: Update) => void) {
    const response = await this.request("/api/events?" + query({ ...filter, after_seq: after }), signal);
    const reader = response.body?.pipeThrough(new TextDecoderStream()).getReader();
    if (!reader) throw new Error("无法接收增量记录");
    let pending = "";
    try {
      while (!signal.aborted) {
        const { done, value } = await reader.read();
        if (done) return;
        pending += value;
        let boundary = pending.indexOf("\n\n");
        while (boundary >= 0) {
          const packet = pending.slice(0, boundary);
          pending = pending.slice(boundary + 2);
          const lines = packet.split("\n");
          const kind = lines.find(line => line.startsWith("event: "))?.slice(7);
          const data = lines.find(line => line.startsWith("data: "))?.slice(6);
          if (kind && data) {
            const update = JSON.parse(data);
            onUpdate({ kind, seq: update.commit_seq ?? after, flow: kind === "flow" ? update : undefined, flowId: update.flow_id, total: update.total });
          }
          boundary = pending.indexOf("\n\n");
        }
        if (pending.length > 262144) throw new Error("增量记录超出大小限制");
      }
    } finally {
      await reader.cancel().catch(() => {});
    }
  }
}

export type RuleGroup = { id: string; name: string; enabled: boolean; source: string };
export type RuleSet = {
  groups: RuleGroup[];
  values: Record<string, string>;
  breakpoints: { id: string; pattern: string; stage: "request" | "response"; enabled: boolean }[];
};
export type Draft = { method?: string; url?: string; headers?: Headers; body?: string; status?: number };
export type Pending = Draft & { id: string; stage: "request" | "response"; body_editable: boolean; deadline: string };
export type Settings = {
  upstream_mode: "auto" | "explicit" | "direct";
  upstream_url: string;
  bypass_hosts: string[];
  paused: boolean;
  mcp_enabled: boolean;
  mcp_token: string;
  storage_mb: number;
  theme: "light" | "dark";
  runtime: Status;
};
export type Certificate = { path: string; proxy_addr: string; lan_addrs: string[] | null; lan_enabled: boolean; lan_addr?: string };
