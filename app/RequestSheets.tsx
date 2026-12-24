import { Scroll, Text, View, effect, signal } from "nsh";
import { Editor } from "nsh/base";
import type { Draft, Headers, Pending } from "./api";
import { Action, Field, Segments, caption, editor, line, numeric } from "./ui";
import { Drawer } from "./overlays";

export function headersText(headers?: Headers) {
  return Object.entries(headers ?? {}).flatMap(([key, values]) => (values ?? []).map(value => key + ": " + value)).join("\n");
}
function parseHeaders(raw: string): Headers {
  const headers: Headers = Object.create(null);
  for (const line of raw.split("\n")) {
    if (!line.trim()) continue;
    const split = line.indexOf(":");
    const name = line.slice(0, split).trim();
    if (split < 1 || !name) throw new Error("请求头或响应头应为「名称: 值」");
    (headers[name] ??= []).push(line.slice(split + 1).trim());
  }
  return headers;
}

function DraftEditor(props: { draft: Draft; stage: "request" | "response"; bodyEditable: boolean; busy: boolean; label: string; submit: (draft: Draft) => Promise<void>; abort?: () => Promise<void>; close: () => void }) {
  const method = signal("GET"), url = signal(""), status = signal("200"), headers = signal(""), body = signal(""), error = signal("");
  effect(() => {
    const d = props.draft;
    method.set(d.method ?? "GET"); url.set(d.url ?? ""); status.set(String(d.status ?? 200));
    headers.set(headersText(d.headers)); body.set(d.body ?? ""); error.set("");
  });
  async function submit() {
    error.set("");
    try {
      const revised: Draft = {};
      if (headers() !== headersText(props.draft.headers)) revised.headers = parseHeaders(headers());
      if (props.bodyEditable && body() !== props.draft.body) revised.body = body();
      if (props.stage === "request") { revised.method = method().trim(); revised.url = url().trim(); }
      else revised.status = Number(status());
      await props.submit(revised);
    } catch (e) { error.set(e instanceof Error ? e.message : String(e)); }
  }
  async function abort() {
    try { await props.abort?.(); } catch (e) { error.set(e instanceof Error ? e.message : String(e)); }
  }
  return <View class="flex-1 min-h-0">
    <Scroll class="flex-1"><View class="p-5 gap-3">
      {props.stage === "request" ? <><Field label="方法" testID="draft-method" value={method()} onChange={method.set} mono /><Field label="请求地址" testID="draft-url" value={url()} onChange={url.set} mono /></> : <Field label="状态码" testID="draft-status" value={status()} onChange={status.set} mono />}
      <Text class={caption}>{props.stage === "request" ? "请求头" : "响应头"}</Text>
      <Editor testID="draft-headers" accessibilityLabel="头字段" class={editor + " h-[135px]"} softWrap value={headers()} onChange={e => headers.set(e.value)} />
      <Text class={caption}>{props.stage === "request" ? "请求体" : "响应体"}</Text>
      {props.bodyEditable ? <Editor testID="draft-body" accessibilityLabel="正文" class={editor + " h-[160px]"} softWrap value={body()} onChange={e => body.set(e.value)} /> : <Text class={caption}>流式、压缩、二进制或超出编辑上限的正文会原样传递。</Text>}
      {Boolean(error()) && <Text class="text-sm text-tap-danger">{error()}</Text>}
    </View></Scroll>
    <View class={line + " border-t border-border px-5 py-3 justify-end"}>
      {props.abort ? <Action label="中止请求" icon="ban" testID="abort-breakpoint" danger disabled={props.busy} onPress={() => void abort()} /> : <Action label="取消" onPress={props.close} />}
      <Action label={props.label} icon={props.abort ? "play" : "arrow-right"} testID={props.abort ? "resume-breakpoint" : "send-compose"} primary disabled={props.busy || props.stage === "request" && !url().trim()} onPress={() => void submit()} />
    </View>
  </View>;
}

export function RequestSheets(props: {
  compose?: Draft;
  isReplay: boolean;
  pending: Pending[];
  interceptOpen: boolean;
  send: (draft: Draft) => Promise<void>;
  decide: (id: string, abort: boolean, draft?: Draft) => Promise<void>;
  closeCompose: () => void;
  closeBreaks: () => void;
}) {
  const selected = signal("");
  const sending = signal(false), deciding = signal(false);
  const current = () => props.pending.find(item => item.id === selected()) ?? props.pending[0];
  const title = () => props.interceptOpen ? "断点拦截" : props.isReplay ? "编辑并重发" : "新建请求";
  const icon = () => props.interceptOpen ? "locate-fixed" : props.isReplay ? "redo" : "plus";
  const close = () => props.interceptOpen ? props.closeBreaks() : props.closeCompose();
  return <Drawer open={props.interceptOpen || Boolean(props.compose)} title={title()} icon={icon()} close={close}>
    {props.interceptOpen ? current() ? <>
      <Scroll horizontal class="max-h-[66px]"><View class="px-5 py-2"><Segments>{props.pending.map((item, index) => <Action segment label={(item.stage === "request" ? "请求 " : "响应 ") + (index + 1)} active={current()?.id === item.id} onPress={() => selected.set(item.id)} />)}</Segments></View></Scroll>
      <View class="px-5 gap-1"><Text class={numeric + " text-foreground"}>{current()?.url}</Text><Text class={caption}>自动放行时间 <Text class={numeric}>{new Date(current()!.deadline).toLocaleTimeString()}</Text></Text></View>
      <DraftEditor draft={current()!} stage={current()!.stage} bodyEditable={current()!.body_editable} busy={deciding()} label="放行继续" close={props.closeBreaks}
        submit={async draft => { const id = current()!.id; deciding.set(true); try { await props.decide(id, false, draft); } finally { deciding.set(false); } }}
        abort={async () => { const id = current()!.id; deciding.set(true); try { await props.decide(id, true); } finally { deciding.set(false); } }} />
    </> : <View class="p-5"><Text class={caption}>没有待处理的断点</Text></View> : props.compose &&
      <DraftEditor draft={props.compose} stage="request" bodyEditable busy={sending()} label="发送请求" close={props.closeCompose} submit={async edited => {
        sending.set(true);
        try { await props.send({ ...props.compose, ...edited }); }
        finally { sending.set(false); }
      }} />}
  </Drawer>;
}
