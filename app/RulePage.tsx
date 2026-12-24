import { Scroll, Text, View, signal } from "nsh";
import { Checkbox, Editor } from "nsh/base";
import { Menu } from "nsh/desktop";
import type { RuleGroup, RuleSet } from "./api";
import { Action, EmptyState, Field, PageHead, Segments, caption, editor, line, numeric } from "./ui";
import { Modal } from "./overlays";
import { Icon } from "./icons";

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

  const addGroup = () => start("new");
  const noData = () => !props.data || props.busy;
  return <>
    <View class="flex-1 min-h-0">
      <PageHead title="规则"><Action label="新建分组" icon="plus" primary disabled={noData()} onPress={addGroup} /></PageHead>
      <View class="flex-1 min-h-0 flex-row">
        {groups().length > 0 && <View class="w-[200px] shrink-0 border-r border-border bg-tap-well">
          <View class={line + " min-h-12 justify-between px-4 border-b border-border"}>
            <Text class="text-sm font-medium">分组</Text><Text class={caption}><Text class={numeric}>{groups().filter(g => g.enabled).length}</Text> 个启用</Text>
          </View>
          <Scroll class="flex-1"><View class="p-2 gap-1">
            {groups().map(item => <View class={line + " pl-2"}>
              <Checkbox accessibilityLabel={"启用 " + item.name} checked={item.enabled} disabled={props.busy} onChange={e => void setGroup({ ...item, enabled: e.checked === true })}
                class="w-4 h-4 border border-input rounded-sm checked:bg-primary hover:border-primary focus-visible:border-primary" />
              <View class="flex-1 min-w-0"><Action label={item.name} icon="folder" nav quiet active={item.id === group()?.id && pane() === "text"} onPress={() => { selected.set(item.id); pane.set("text"); }} /></View>
            </View>)}
          </View></Scroll>
          <View class={line + " justify-between p-2 border-t border-border"}>
            <View class="flex-row"><Action label="上移" icon="arrow-up" iconOnly quiet disabled={props.busy || group()?.id === groups()[0]?.id} onPress={() => move(-1)} />
              <Action label="下移" icon="arrow-down" iconOnly quiet disabled={props.busy || group()?.id === groups().at(-1)?.id} onPress={() => move(1)} /></View>
            <View class="flex-row gap-1"><Action label="重命名" quiet disabled={props.busy} onPress={() => start("rename")} />
              <Action label="删除分组" icon="trash" iconOnly danger disabled={props.busy} onPress={() => start("delete")} /></View>
          </View>
        </View>}
        <View class="flex-1 min-w-0 min-h-0 gap-3 p-5">
          <View class={line + " justify-between"}>
            <Segments>
              <Action label="规则文本" icon="file-text" segment active={pane() === "text"} onPress={() => pane.set("text")} />
              <Action label="Values" icon="table" segment active={pane() === "values"} onPress={() => pane.set("values")} />
            </Segments>
            {pane() === "text" && group() && <Text class={caption}>{group()?.enabled ? "分组已启用" : "分组已停用"}</Text>}
          </View>
          {pane() === "text" ? group() ? <>
            <View class={line + " justify-between"}>
              <Text class="min-w-0 text-base font-semibold truncate">{group()?.name}</Text>
              <Action label="插入示例" icon="plus" quiet onPress={() => void Menu.popup(snippets.map(item => ({ label: item, onSelect: () => source(currentSource() + (currentSource() ? "\n" : "") + item) })))} />
            </View>
            <Editor testID="rule-source" accessibilityLabel="规则文本" class={editor + " flex-1"} value={currentSource()} onChange={e => source(e.value)} autoClose={false} />
            <View class={line + " justify-between"}>
              <Text class={caption}>每行填写一个匹配条件和对应动作</Text>
              <View class={line}>
                <Action label="还原更改" icon="rotate-cw" quiet onPress={() => source(group()?.source ?? "")} />
                <Action label="保存规则" icon="check" testID="save-rules" primary disabled={props.busy} onPress={() => { const g = group(); if (g) void setGroup({ ...g, source: currentSource() }); }} />
              </View>
            </View>
          </> : <EmptyState icon="layers" title={props.data ? "还没有规则分组" : "等待代理连接"} detail={props.data ? "新建分组后，可按域名或路径匹配请求" : "代理连接后，这里会显示保存的规则"}
            action={props.data ? <Action label="新建分组" icon="plus" primary disabled={props.busy} onPress={addGroup} testID="empty-new-group" /> : undefined} /> :
            valueKey() ? <>
              <View class={line + " justify-between"}><Text class={caption}>在规则中用 {"{名称}"} 引用 Value</Text><Action label="新增 Value" icon="plus" disabled={noData()} onPress={() => start("value")} /></View>
              <View class="flex-1 min-h-0 flex-row gap-3">
                <Scroll class="w-[148px] shrink-0"><View class="gap-1">{keys().map(key => <Action label={key} active={key === valueKey()} nav quiet onPress={() => pickedValue.set(key)} />)}</View></Scroll>
                <View class="flex-1 min-w-0 gap-2">
                  <Text class="font-mono text-sm">{"{" + valueKey() + "}"}</Text>
                  <Editor accessibilityLabel="Value 内容" class={editor + " flex-1"} value={valueDrafts()[valueKey()] ?? props.data?.values[valueKey()] ?? ""} onChange={e => valueDrafts.update(old => ({ ...old, [valueKey()]: e.value }))} />
                  <View class={line + " justify-end"}><Action label="删除 Value" icon="trash" danger disabled={props.busy} onPress={() => start("deleteValue")} />
                    <Action label="保存 Value" icon="check" primary disabled={props.busy} onPress={() => { const key = valueKey(); void change({ values: { ...props.data?.values, [key]: valueDrafts()[key] ?? props.data?.values[key] ?? "" } }); }} /></View>
                </View>
              </View>
            </> : <EmptyState icon="table" title="还没有 Value" detail="保存一段内容，即可在规则中重复使用"
              action={<Action label="新增 Value" icon="plus" primary disabled={noData()} onPress={() => start("value")} />} />}
          {Boolean(props.data?.breakpoints.length) && <View class="gap-1 border-t border-border pt-2">
            <View class={line}><Icon name="locate-fixed" /><Text class={caption}>从流量列表添加的断点</Text></View>
            <Scroll class="max-h-[124px]"><View class="gap-1">{props.data?.breakpoints.map(b => <View class={line}>
              <Checkbox checked={b.enabled} disabled={props.busy} accessibilityLabel="启用断点" onChange={e => void change({ breakpoints: props.data?.breakpoints.map(item => item.id === b.id ? { ...item, enabled: e.checked === true } : item) })} class="w-4 h-4 border border-input rounded-sm checked:bg-primary hover:border-primary focus-visible:border-primary" />
              <Text class={numeric + " flex-1 text-muted-foreground truncate"}>{b.pattern}</Text>
              <Action label="删除断点" icon="trash" iconOnly danger disabled={props.busy} onPress={() => void change({ breakpoints: props.data?.breakpoints.filter(item => item.id !== b.id) })} />
            </View>)}</View></Scroll>
          </View>}
        </View>
      </View>
    </View>
    <Modal testID="rule-modal" open={Boolean(modal())} title={title()} icon={removing() ? "trash" : "folder"} danger={removing()} close={() => modal.set(undefined)}
      footer={<><Action label="取消" onPress={() => modal.set(undefined)} /><Action label={removing() ? "删除" : "保存"} icon={removing() ? "trash" : "check"} primary={!removing()} danger={removing()} disabled={props.busy || !removing() && !name().trim()} onPress={confirm} /></>}>
      {removing() ? <Text class="text-sm text-muted-foreground">确定删除「{modal() === "delete" ? group()?.name : valueKey()}」？</Text> : <Field label="名称" value={name()} onChange={name.set} onSubmit={confirm} />}
    </Modal>
  </>;
}
