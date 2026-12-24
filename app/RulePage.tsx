import { Scroll, Text, View, signal } from "nsh";
import { Checkbox, Dialog, Editor } from "nsh/base";
import { Menu } from "nsh/desktop";
import type { RuleGroup, RuleSet } from "./api";
import { Action, Field, PageHead, caption, editor, line } from "./ui";

const snippets = ["/api/catalog file://catalog.json", "/api/state resBody://{mock.json}", "/api/state resHeaders://{headers.json}", "/api/state reqHeaders://X-Debug=local", "/api/state resDelay://500", "/api/state statusCode://503", "/api/state proxy://127.0.0.1:7897", "/api/state https://example.com/api/state", "/api/state break://response"];
const newID = () => Date.now().toString(36) + Math.random().toString(36).slice(2);

export function RulePage(props: { data?: RuleSet; save: (data: RuleSet) => Promise<void>; busy: boolean; failure: (error: unknown) => void }) {
  const pane = signal<"text" | "values">("text");
  const selected = signal("");
  const pickedValue = signal("");
  const ruleDrafts = signal<Record<string, string>>({});
  const valueDrafts = signal<Record<string, string>>({});
  const modal = signal<"new" | "rename" | "value" | "delete" | "deleteValue" | undefined>(undefined);
  const name = signal("");
  const groups = () => props.data?.groups ?? [];
  const group = () => groups().find(item => item.id === selected()) ?? groups()[0];
  const keys = () => Object.keys(props.data?.values ?? {});
  const valueKey = () => keys().includes(pickedValue()) ? pickedValue() : keys()[0];
  const setGroup = (item: RuleGroup) => change({ groups: groups().map(g => item.id === g.id ? item : g) });
  const currentSource = () => { const g = group(); return g ? ruleDrafts()[g.id] ?? g.source : ""; };

  async function change(data: Partial<RuleSet>, complete?: () => void) {
    if (!props.data || props.busy) return;
    try { await props.save({ ...props.data, ...data }); complete?.(); }
    catch (error) { props.failure(error); }
  }
  function start(kind: NonNullable<ReturnType<typeof modal>>) {
    name.set(kind === "rename" ? group()?.name ?? "" : "");
    modal.set(kind);
  }
  function confirm() {
    const text = name().trim(), current = group(), key = valueKey();
    const done = () => modal.set(undefined);
    switch (modal()) {
      case "new": {
        if (!text) return;
        const item = { id: newID(), name: text, source: "", enabled: true };
        void change({ groups: [...groups(), item] }, () => { selected.set(item.id); done(); });
        return;
      }
      case "rename": if (current && text) void change({ groups: groups().map(g => g.id === current.id ? { ...g, name: text } : g) }, done); return;
      case "delete": if (current) void change({ groups: groups().filter(g => g.id !== current.id) }, done); return;
      case "value": {
        if (text && !keys().includes(text)) void change({ values: { ...props.data?.values, [text]: "" } }, () => { pickedValue.set(text); done(); });
        return;
      }
      case "deleteValue": {
        if (!key) return;
        const values = { ...props.data?.values };
        delete values[key];
        void change({ values }, done);
      }
    }
  }
  function move(direction: number) {
    const list = [...groups()];
    const index = list.findIndex(item => item.id === group()?.id);
    const next = index + direction;
    if (next < 0 || next >= list.length) return;
    [list[index], list[next]] = [list[next], list[index]];
    void change({ groups: list });
  }
  function source(value: string) {
    const g = group();
    if (g) ruleDrafts.update(old => ({ ...old, [g.id]: value }));
  }
  const title = () => ({ new: "新建分组", rename: "重命名分组", value: "新增 Value", delete: "删除分组", deleteValue: "删除 Value" })[modal() ?? "new"];
  const removing = () => modal() === "delete" || modal() === "deleteValue";

  return <View class="flex-1">
    <PageHead title="规则"><Action label="新建分组" disabled={!props.data || props.busy} onPress={() => start("new")} /></PageHead>
    <View class="flex-1 flex-row">
      <Scroll class="w-[192px] border-r border-border bg-tap-frame"><View class="p-3 gap-2">
        <View class={line + " justify-between"}><Text class="font-semibold">分组</Text><Text class={caption}>{groups().filter(g => g.enabled).length} 个启用</Text></View>
        {groups().map(item => <View class={line}>
          <Checkbox accessibilityLabel={"启用" + item.name} checked={item.enabled} disabled={props.busy} onChange={e => void setGroup({ ...item, enabled: e.checked === true })} class="w-4 h-4 border border-input rounded-sm checked:bg-primary" />
          <Action label={item.name} active={item.id === group()?.id} onPress={() => { selected.set(item.id); pane.set("text"); }} />
        </View>)}
        {group() && <View class="gap-2 pt-2">
          <View class={line}><Action label="上移" disabled={props.busy || group()?.id === groups()[0]?.id} onPress={() => move(-1)} /><Action label="下移" disabled={props.busy || group()?.id === groups().at(-1)?.id} onPress={() => move(1)} /></View>
          <View class={line}><Action label="重命名" disabled={props.busy} onPress={() => start("rename")} /><Action label="删除" danger disabled={props.busy} onPress={() => start("delete")} /></View>
        </View>}
      </View></Scroll>
      <View class="flex-1 gap-3 p-4">
        <View class={line + " justify-between"}><Text class="text-base font-semibold">{pane() === "text" ? group()?.name ?? "规则编辑器" : "Values"}</Text><View class={line}>
          <Action label="规则文本" active={pane() === "text"} onPress={() => pane.set("text")} /><Action label="Values" active={pane() === "values"} onPress={() => pane.set("values")} />
        </View></View>
        {pane() === "text" ? group() ? <>
          <View class={line + " justify-between"}><Action label="插入语法" onPress={() => void Menu.popup(snippets.map(item => ({ label: item, onSelect: () => source(currentSource() + (currentSource() ? "\n" : "") + item) })))} /><Text class={caption}>每行填写匹配条件和动作</Text></View>
          <Editor testID="rule-source" accessibilityLabel="规则文本" class={editor + " flex-1"} value={currentSource()} onChange={e => source(e.value)} autoClose={false} />
          <View class={line + " justify-between"}><Text class={caption}>{group()?.enabled ? "分组已启用" : "分组已停用"}</Text><View class={line}>
            <Action label="还原更改" onPress={() => source(group()?.source ?? "")} />
            <Action label="保存规则" testID="save-rules" primary disabled={props.busy} onPress={() => { const g = group(); if (g) void setGroup({ ...g, source: currentSource() }); }} />
          </View></View>
        </> : <Text class={caption}>新建分组后开始编写规则</Text> : <>
          <View class={line}><Action label="新增 Value" disabled={!props.data || props.busy} onPress={() => start("value")} /><Text class={caption}>在规则中使用 {"{名称}"} 引用</Text></View>
          <View class="flex-1 flex-row gap-3">
            <Scroll class="w-[143px]"><View class="gap-1">{keys().map(key => <Action label={key} active={key === valueKey()} onPress={() => pickedValue.set(key)} />)}</View></Scroll>
            {valueKey() ? <View class="flex-1 gap-2">
              <Text class="font-mono text-sm">{"{" + valueKey() + "}"}</Text>
              <Editor accessibilityLabel="Value 内容" class={editor + " flex-1"} value={valueDrafts()[valueKey()] ?? props.data?.values[valueKey()] ?? ""} onChange={e => valueDrafts.update(old => ({ ...old, [valueKey()]: e.value }))} />
              <View class={line + " justify-end"}><Action label="删除 Value" danger disabled={props.busy} onPress={() => start("deleteValue")} /><Action label="保存 Value" primary disabled={props.busy} onPress={() => { const key = valueKey(); void change({ values: { ...props.data?.values, [key]: valueDrafts()[key] ?? props.data?.values[key] ?? "" } }); }} /></View>
            </View> : <Text class={caption}>没有 Value</Text>}
          </View>
        </>}
        {Boolean(props.data?.breakpoints.length) && <View class="gap-1 border-t border-border pt-2">
          <Text class={caption}>从流量列表添加的断点</Text>
          {props.data?.breakpoints.map(b => <View class={line}><Checkbox checked={b.enabled} disabled={props.busy} accessibilityLabel="启用断点" onChange={e => void change({ breakpoints: props.data?.breakpoints.map(item => item.id === b.id ? { ...item, enabled: e.checked === true } : item) })} class="w-4 h-4 border border-input rounded-sm checked:bg-primary" /><Text class={"flex-1 " + caption}>{b.pattern}</Text><Action label="删除" danger disabled={props.busy} onPress={() => void change({ breakpoints: props.data?.breakpoints.filter(item => item.id !== b.id) })} /></View>)}
        </View>}
      </View>
    </View>
    <Dialog open={Boolean(modal())} onOpenChange={e => { if (!e.open) modal.set(undefined); }} animation="fade" accessibilityLabel={title()} class="bg-background rounded-lg">
      <View class="w-[350px] p-5 gap-3"><Text class="text-lg font-semibold">{title()}</Text>
        {removing() ? <Text>确定删除 {modal() === "delete" ? group()?.name : valueKey()}？</Text> : <Field label="名称" value={name()} onChange={name.set} onSubmit={confirm} />}
        <View class={line + " justify-end"}><Action label="取消" onPress={() => modal.set(undefined)} /><Action label={removing() ? "删除" : "保存"} primary disabled={props.busy || !removing() && !name().trim()} onPress={confirm} /></View>
      </View>
    </Dialog>
  </View>;
}
