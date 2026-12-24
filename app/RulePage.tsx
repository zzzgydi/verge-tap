import { Scroll, Text, View, effect, keymap, signal } from "nsh";
import { Button, Editor } from "nsh/base";
import { Menu } from "nsh/desktop";
import type { RuleGroup, RuleSet } from "./api";
import { Action, EmptyState, Field, Segments, TapCheckbox, TapSwitch, caption, line, numeric } from "./ui";
import { Modal } from "./overlays";
import { Icon } from "./icons";

const snippets = [
  { label: "本地文件映射 · file://", rule: "/api/catalog file://catalog.json" },
  { label: "Mock 响应正文 · resBody://", rule: "/api/state resBody://{mock.json}" },
  { label: "覆盖响应头 · resHeaders://", rule: "/api/state resHeaders://{headers.json}" },
  { label: "注入请求头 · reqHeaders://", rule: "/api/state reqHeaders://X-Debug=local" },
  { label: "模拟延迟 · resDelay://", rule: "/api/state resDelay://500" },
  { label: "强制状态码 · statusCode://", rule: "/api/state statusCode://503" },
  { label: "转发上游代理 · proxy://", rule: "/api/state proxy://127.0.0.1:7897" },
  { label: "目标地址重写 · https://", rule: "/api/state https://example.com/api/state" },
  { label: "响应断点拦截 · break://", rule: "/api/state break://response" },
];

const rulePlaceholder =
  "# 每行一条规则：匹配条件 + 动作（支持 # 注释）\n" +
  "# /api/catalog file://catalog.json\n" +
  "# /api/state resBody://{mock.json}\n" +
  "# /api/state resDelay://500";

const newID = () => Date.now().toString(36) + Math.random().toString(36).slice(2);

function analyzeRules(source: string): { count: number; warning?: string } {
  let count = 0;
  let warning: string | undefined;
  const rows = source.split("\n");
  for (let index = 0; index < rows.length; index++) {
    const trimmed = rows[index].trim();
    if (!trimmed || trimmed.startsWith("#")) continue;
    const parts = trimmed.split(/\s+/);
    if (parts.length < 2) {
      if (!warning) warning = "第 " + (index + 1) + " 行缺少动作";
      continue;
    }
    count++;
  }
  return { count, warning };
}

function GroupRow(props: {
  item: RuleGroup;
  selected: boolean;
  index: number;
  total: number;
  busy: boolean;
  ruleCount: number;
  onSelect: () => void;
  onToggle: (enabled: boolean) => void;
  onMove: (direction: number) => void;
  onRename: () => void;
  onDelete: () => void;
}) {
  const hovered = signal(false);

  function openMenu(at?: { x: number; y: number }) {
    void Menu.popup(
      [
        { label: props.item.enabled ? "停用分组" : "启用分组", onSelect: () => props.onToggle(!props.item.enabled) },
        { label: "重命名", onSelect: props.onRename },
        { type: "separator" },
        { label: "上移", disabled: props.busy || props.index === 0, onSelect: () => props.onMove(-1) },
        { label: "下移", disabled: props.busy || props.index >= props.total - 1, onSelect: () => props.onMove(1) },
        { type: "separator" },
        { label: "删除分组", destructive: true, disabled: props.busy, onSelect: props.onDelete },
      ],
      at,
    );
  }

  return (
    <View
      onMouseEnter={() => hovered.set(true)}
      onMouseLeave={() => hovered.set(false)}
      onContextMenu={event => openMenu(event.pagePosition)}
      class={
        "h-9 flex-row items-center gap-2 rounded-lg pl-2.5 pr-1.5 transition-colors duration-150 " +
        (props.selected ? "bg-accent" : "hover:bg-tap-hover")
      }
    >
      <TapCheckbox
        accessibilityLabel={"启用 " + props.item.name}
        checked={props.item.enabled}
        disabled={props.busy}
        onChange={props.onToggle}
      />
      <Button
        accessibilityLabel={"选择分组 " + props.item.name}
        selected={props.selected}
        onPress={props.onSelect}
        class="flex-1 min-w-0 h-full flex-row items-center justify-between gap-1.5"
      >
        <Text
          class={
            "flex-1 min-w-0 text-[13px] truncate " +
            (props.selected
              ? "font-medium text-accent-foreground"
              : props.item.enabled
                ? "text-foreground"
                : "text-muted-foreground")
          }
        >
          {props.item.name}
        </Text>
        {!(hovered() || props.selected) && props.ruleCount > 0 && (
          <Text class="shrink-0 font-mono text-[11px] text-muted-foreground/75 pr-1">{props.ruleCount}</Text>
        )}
      </Button>
      {(hovered() || props.selected) && (
        <Action
          label="分组操作"
          icon="more-horizontal"
          iconOnly
          compact
          quiet
          disabled={props.busy}
          onPress={() => openMenu()}
        />
      )}
    </View>
  );
}

export function RulePage(props: { data?: RuleSet; save: (data: RuleSet) => Promise<void>; busy: boolean; failure: (error: unknown) => void }) {
  const pane = signal<"text" | "values">("text");
  const selected = signal("");
  const pickedValue = signal("");
  const ruleDrafts = signal<Record<string, string>>({});
  const valueDrafts = signal<Record<string, string>>({});
  const modal = signal<"new" | "rename" | "value" | "delete" | "deleteValue" | undefined>(undefined);
  const targetGroupId = signal("");
  const name = signal("");

  const groups = () => props.data?.groups ?? [];
  const group = () => groups().find(item => item.id === selected()) ?? groups()[0];
  const modalGroup = () => groups().find(item => item.id === targetGroupId()) ?? group();
  const keys = () => Object.keys(props.data?.values ?? {});
  const valueKey = () => keys().includes(pickedValue()) ? pickedValue() : keys()[0];

  const currentSource = () => {
    const active = group();
    return active ? ruleDrafts()[active.id] ?? active.source : "";
  };
  const currentValueText = () => {
    const key = valueKey();
    return key ? valueDrafts()[key] ?? props.data?.values[key] ?? "" : "";
  };
  const ruleDirty = () => {
    const active = group();
    return Boolean(active && currentSource() !== active.source);
  };
  const valueDirty = () => {
    const key = valueKey();
    return Boolean(key && currentValueText() !== (props.data?.values[key] ?? ""));
  };
  const isDirty = () => pane() === "text" ? ruleDirty() : valueDirty();
  const stats = () => analyzeRules(currentSource());
  const enabledCount = () => groups().filter(item => item.enabled).length;

  async function change(data: Partial<RuleSet>, complete?: () => void) {
    if (!props.data || props.busy) return;
    try { await props.save({ ...props.data, ...data }); complete?.(); }
    catch (error) { props.failure(error); }
  }

  function setGroup(item: RuleGroup) {
    return change({ groups: groups().map(existing => item.id === existing.id ? item : existing) });
  }

  function setSource(value: string) {
    const active = group();
    if (active) ruleDrafts.update(old => ({ ...old, [active.id]: value }));
  }

  function setValueDraft(value: string) {
    const key = valueKey();
    if (key) valueDrafts.update(old => ({ ...old, [key]: value }));
  }

  function saveCurrent() {
    if (props.busy) return;
    if (pane() === "text") {
      const active = group();
      if (!active) return;
      const text = currentSource();
      void setGroup({ ...active, source: text }).then(() => {
        ruleDrafts.update(old => {
          const copy = { ...old };
          delete copy[active.id];
          return copy;
        });
      });
    } else {
      const key = valueKey();
      if (!key) return;
      const text = currentValueText();
      void change({ values: { ...props.data?.values, [key]: text } }, () => {
        valueDrafts.update(old => {
          const copy = { ...old };
          delete copy[key];
          return copy;
        });
      });
    }
  }

  function revertCurrent() {
    if (pane() === "text") {
      const active = group();
      if (active) {
        ruleDrafts.update(old => {
          const copy = { ...old };
          delete copy[active.id];
          return copy;
        });
      }
    } else {
      const key = valueKey();
      if (key) {
        valueDrafts.update(old => {
          const copy = { ...old };
          delete copy[key];
          return copy;
        });
      }
    }
  }

  effect(() => keymap.bind("mod+s", () => saveCurrent(), { when: "always" }));

  function start(kind: NonNullable<ReturnType<typeof modal>>, forGroup?: RuleGroup) {
    targetGroupId.set(forGroup?.id ?? group()?.id ?? "");
    name.set(kind === "rename" ? (forGroup ?? group())?.name ?? "" : "");
    modal.set(kind);
  }

  function confirm() {
    const text = name().trim();
    const target = modalGroup();
    const key = valueKey();
    const done = () => modal.set(undefined);
    switch (modal()) {
      case "new": {
        if (!text) return;
        const item = { id: newID(), name: text, source: "", enabled: true };
        void change({ groups: [...groups(), item] }, () => { selected.set(item.id); pane.set("text"); done(); });
        return;
      }
      case "rename":
        if (target && text) void change({ groups: groups().map(item => item.id === target.id ? { ...item, name: text } : item) }, done);
        return;
      case "delete":
        if (target) void change({ groups: groups().filter(item => item.id !== target.id) }, done);
        return;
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

  function moveGroup(item: RuleGroup, direction: number) {
    const list = [...groups()];
    const index = list.findIndex(existing => existing.id === item.id);
    const next = index + direction;
    if (index < 0 || next < 0 || next >= list.length) return;
    [list[index], list[next]] = [list[next], list[index]];
    void change({ groups: list });
  }

  function openSnippets() {
    void Menu.popup(
      snippets.map(item => ({
        label: item.label,
        onSelect: () => setSource(currentSource() + (currentSource() ? "\n" : "") + item.rule),
      })),
    );
  }

  const modalTitle = () => ({ new: "新建分组", rename: "重命名分组", value: "新增 Value", delete: "删除分组", deleteValue: "删除 Value" })[modal() ?? "new"];
  const removing = () => modal() === "delete" || modal() === "deleteValue";
  const noData = () => !props.data || props.busy;

  return <>
    <View class="flex-1 min-h-0 flex-row">
      {/* Left pane: compact group list */}
      <View class="w-[232px] shrink-0 border-r border-border bg-tap-well">
        <View desktop={{ windowDrag: true }} class="h-11 shrink-0 flex-row items-center justify-between border-b border-border px-3">
          <View class="flex-row items-center gap-2 min-w-0">
            <Text class="text-[13px] font-semibold text-foreground truncate">规则分组</Text>
            {groups().length > 0 && (
              <View class="rounded-full bg-muted px-1.5 py-0.5">
                <Text class="font-mono text-[11px] text-muted-foreground">{enabledCount()}/{groups().length}</Text>
              </View>
            )}
          </View>
          <Action label="新建分组" icon="plus" iconOnly compact quiet disabled={noData()} onPress={() => start("new")} testID="new-group" />
        </View>

        <Scroll class="flex-1 min-h-0">
          {groups().length > 0 ? (
            <View class="p-1.5 gap-0.5">
              {groups().map((item, index) => (
                <GroupRow
                  item={item}
                  selected={item.id === group()?.id && pane() === "text"}
                  index={index}
                  total={groups().length}
                  busy={props.busy}
                  ruleCount={analyzeRules(ruleDrafts()[item.id] ?? item.source).count}
                  onSelect={() => { selected.set(item.id); pane.set("text"); }}
                  onToggle={enabled => void setGroup({ ...item, enabled })}
                  onMove={direction => moveGroup(item, direction)}
                  onRename={() => start("rename", item)}
                  onDelete={() => start("delete", item)}
                />
              ))}
            </View>
          ) : (
            <View class="px-3 py-8 items-center gap-1.5">
              <Text class="text-xs text-muted-foreground">{props.data ? "暂无规则分组" : "等待代理连接"}</Text>
              {props.data && <Text class="text-[11px] text-muted-foreground/75 text-center">点击右上角 + 创建分组</Text>}
            </View>
          )}
        </Scroll>

        {Boolean(props.data?.breakpoints.length) && (
          <View class="shrink-0 border-t border-border p-2 gap-1">
            <View class="flex-row items-center justify-between px-1.5 pb-0.5">
              <View class="flex-row items-center gap-1.5">
                <Icon name="locate-fixed" size={12} tone="tap-warning" />
                <Text class="text-[11px] font-medium text-muted-foreground">断点规则</Text>
              </View>
              <Text class="font-mono text-[11px] text-muted-foreground">{props.data?.breakpoints.length}</Text>
            </View>
            <Scroll class="max-h-[112px]">
              <View class="gap-0.5">
                {props.data?.breakpoints.map(item => (
                  <View class="h-7 flex-row items-center gap-1.5 rounded-md px-1.5 hover:bg-tap-hover">
                    <TapCheckbox
                      checked={item.enabled}
                      disabled={props.busy}
                      accessibilityLabel="启用断点"
                      onChange={enabled => void change({ breakpoints: props.data?.breakpoints.map(existing => existing.id === item.id ? { ...existing, enabled } : existing) })}
                    />
                    <Text class="font-mono text-[11px] flex-1 min-w-0 text-muted-foreground truncate">{item.pattern}</Text>
                    <Action
                      label="删除断点"
                      icon="trash"
                      iconOnly
                      compact
                      quiet
                      disabled={props.busy}
                      onPress={() => void change({ breakpoints: props.data?.breakpoints.filter(existing => existing.id !== item.id) })}
                    />
                  </View>
                ))}
              </View>
            </Scroll>
          </View>
        )}
      </View>

      {/* Right pane: single-row 44px bar + full-bleed editor + 28px status bar */}
      <View class="flex-1 min-w-0 min-h-0 bg-background">
        <View desktop={{ windowDrag: true }} class="h-11 shrink-0 flex-row items-center justify-between gap-3 border-b border-border px-4">
          <View class="flex-1 min-w-0 flex-row items-center gap-2.5">
            {pane() === "text" ? (
              group() ? (
                <>
                  <View class={"size-2 shrink-0 rounded-full " + (group()!.enabled ? "bg-tap-green" : "bg-muted-foreground/40")} />
                  <Text class="text-sm font-semibold text-foreground truncate">{group()!.name}</Text>
                  <TapSwitch
                    size="sm"
                    accessibilityLabel={"启用分组 " + group()!.name}
                    checked={group()!.enabled}
                    disabled={props.busy}
                    onChange={enabled => void setGroup({ ...group()!, enabled })}
                  />
                  {ruleDirty() && <Text class="shrink-0 text-[11px] font-medium text-accent-foreground">未保存</Text>}
                </>
              ) : (
                <Text class="text-sm font-semibold text-foreground">规则</Text>
              )
            ) : (
              <>
                <Text class="text-sm font-semibold text-foreground">Values</Text>
                {valueKey() && <Text class="font-mono text-xs text-muted-foreground truncate">{"{" + valueKey() + "}"}</Text>}
                {valueDirty() && <Text class="shrink-0 text-[11px] font-medium text-accent-foreground">未保存</Text>}
              </>
            )}
          </View>

          <View class="shrink-0 flex-row items-center gap-2">
            <Segments>
              <Action label="规则" segment active={pane() === "text"} onPress={() => pane.set("text")} />
              <Action label="Values" segment active={pane() === "values"} onPress={() => pane.set("values")} />
            </Segments>

            {pane() === "text" && group() && (
              <>
                <Action label="语法示例" icon="file-text" compact quiet onPress={openSnippets} />
                <Action
                  label="保存"
                  icon="check"
                  testID="save-rules"
                  compact
                  primary={ruleDirty()}
                  quiet={!ruleDirty()}
                  disabled={props.busy}
                  onPress={saveCurrent}
                />
              </>
            )}

            {pane() === "values" && (
              <>
                <Action label="新增 Value" icon="plus" compact quiet disabled={noData()} onPress={() => start("value")} />
                {valueKey() && (
                  <Action
                    label="保存"
                    icon="check"
                    compact
                    primary={valueDirty()}
                    quiet={!valueDirty()}
                    disabled={props.busy}
                    onPress={saveCurrent}
                  />
                )}
              </>
            )}
          </View>
        </View>

        {/* Full-bleed editor body */}
        {pane() === "text" ? (
          group() ? (
            <Editor
              testID="rule-source"
              accessibilityLabel="规则文本"
              class="flex-1 min-h-0 bg-background font-mono"
              classes={{
                gutter: "bg-tap-well/60 border-r border-border/60",
                lineNumber: "text-xs text-muted-foreground/70",
                activeLine: "bg-tap-hover/70",
              }}
              fontSize={13}
              lineHeight={21}
              placeholder={rulePlaceholder}
              value={currentSource()}
              onChange={event => setSource(event.value)}
              autoClose={false}
            />
          ) : (
            <EmptyState
              icon="layers"
              title={props.data ? "还没有规则分组" : "等待代理连接"}
              detail={props.data ? "新建分组后，可按域名或路径拦截、映射与改写请求" : "代理连接后，这里会显示保存的规则"}
              action={props.data ? <Action label="新建分组" icon="plus" primary disabled={props.busy} onPress={() => start("new")} testID="empty-new-group" /> : undefined}
            />
          )
        ) : valueKey() ? (
          <View class="flex-1 min-h-0 flex-row">
            <Scroll class="w-[172px] shrink-0 border-r border-border bg-tap-well/45">
              <View class="p-1.5 gap-0.5">
                {keys().map(key => (
                  <View
                    onContextMenu={event => void Menu.popup([{ label: "删除 Value", destructive: true, onSelect: () => { pickedValue.set(key); start("deleteValue"); } }], event.pagePosition)}
                    class={
                      "h-8 flex-row items-center gap-1 rounded-md pl-2.5 pr-1 transition-colors duration-150 " +
                      (key === valueKey() ? "bg-accent" : "hover:bg-tap-hover")
                    }
                  >
                    <Button
                      accessibilityLabel={"选择 Value " + key}
                      selected={key === valueKey()}
                      onPress={() => pickedValue.set(key)}
                      class="flex-1 min-w-0 h-full flex-row items-center"
                    >
                      <Text class={"font-mono text-xs truncate " + (key === valueKey() ? "font-medium text-accent-foreground" : "text-foreground")}>{key}</Text>
                    </Button>
                    {key === valueKey() && (
                      <Action label="删除 Value" icon="trash" iconOnly compact quiet disabled={props.busy} onPress={() => start("deleteValue")} />
                    )}
                  </View>
                ))}
              </View>
            </Scroll>
            <Editor
              accessibilityLabel="Value 内容"
              class="flex-1 min-h-0 bg-background font-mono"
              classes={{
                gutter: "bg-tap-well/60 border-r border-border/60",
                lineNumber: "text-xs text-muted-foreground/70",
                activeLine: "bg-tap-hover/70",
              }}
              fontSize={13}
              lineHeight={21}
              placeholder="输入可在规则中用 {名称} 引用的 JSON、文本或头字段…"
              value={currentValueText()}
              onChange={event => setValueDraft(event.value)}
            />
          </View>
        ) : (
          <EmptyState
            icon="table"
            title="还没有 Value"
            detail="保存一段 JSON 或文本，即可在规则中通过 {名称} 复用"
            action={<Action label="新增 Value" icon="plus" primary disabled={noData()} onPress={() => start("value")} />}
          />
        )}

        {/* Slim 28px bottom status bar */}
        <View class="h-7 shrink-0 flex-row items-center justify-between border-t border-border bg-tap-well/60 px-4">
          <View class="flex-row items-center gap-2 min-w-0">
            {pane() === "text" && group() ? (
              <>
                <View class={"size-1.5 shrink-0 rounded-full " + (stats().warning ? "bg-tap-warning" : stats().count > 0 ? "bg-tap-green" : "bg-muted-foreground/45")} />
                <Text class={"text-[11px] truncate " + (stats().warning ? "text-tap-warning" : "text-muted-foreground")}>
                  {stats().warning
                    ? stats().warning
                    : stats().count > 0
                      ? stats().count + " 条有效规则 · 语法正常"
                      : "0 条规则 · 每行填写匹配条件与动作"}
                </Text>
              </>
            ) : pane() === "values" ? (
              <Text class="text-[11px] text-muted-foreground truncate">
                {keys().length > 0 ? "共 " + keys().length + " 个 Value · 在规则中通过 {名称} 引用" : "暂无 Value"}
              </Text>
            ) : (
              <Text class="text-[11px] text-muted-foreground">Whistle 规则工作台</Text>
            )}
          </View>

          <View class="shrink-0 flex-row items-center gap-3">
            {isDirty() && (
              <Button accessibilityLabel="撤销修改" onPress={revertCurrent} class="px-1 py-0.5 rounded hover:bg-tap-hover">
                <Text class="text-[11px] text-muted-foreground">撤销修改</Text>
              </Button>
            )}
            <Button
              accessibilityLabel="保存规则"
              disabled={props.busy || (pane() === "text" ? !group() : !valueKey())}
              onPress={saveCurrent}
              class="px-1 py-0.5 rounded hover:bg-tap-hover disabled:opacity-45"
            >
              <Text class={"font-mono text-[11px] " + (isDirty() ? "font-medium text-accent-foreground" : "text-muted-foreground")}>⌘S 保存</Text>
            </Button>
          </View>
        </View>
      </View>
    </View>

    <Modal
      testID="rule-modal"
      open={Boolean(modal())}
      title={modalTitle()}
      icon={removing() ? "trash" : modal() === "rename" ? "pencil" : "folder"}
      danger={removing()}
      close={() => modal.set(undefined)}
      footer={
        <>
          <Action label="取消" onPress={() => modal.set(undefined)} />
          <Action
            label={removing() ? "删除" : "保存"}
            icon={removing() ? "trash" : "check"}
            primary={!removing()}
            danger={removing()}
            disabled={props.busy || (!removing() && !name().trim())}
            onPress={confirm}
          />
        </>
      }
    >
      {removing() ? (
        <Text class="text-sm text-muted-foreground">
          确定删除「{modal() === "delete" ? modalGroup()?.name : valueKey()}」？
        </Text>
      ) : (
        <Field label="名称" placeholder={modal() === "value" ? "例如 mock.json" : "例如 本地联调"} value={name()} onChange={name.set} onSubmit={confirm} />
      )}
    </Modal>
  </>;
}
