import { Text, View } from "nsh";
import { Button, Input } from "nsh/base";

export const caption = "text-xs text-muted-foreground";
export const line = "flex-row items-center gap-2";
export const field = "border border-input rounded-md px-2 py-1.5 text-sm text-foreground";
export const editor = "border border-input bg-background rounded-md font-mono";

export function Action(props: { label: string; onPress: () => void; primary?: boolean; active?: boolean; quiet?: boolean; danger?: boolean; disabled?: boolean; testID?: string }) {
  return <Button testID={props.testID} disabled={props.disabled} onPress={props.onPress} class={
    "px-2.5 py-1.5 border rounded-md transition duration-150 " + (props.primary ? "bg-primary border-primary hover:opacity-90" : props.active ? "bg-accent border-accent" : props.quiet ? "border-transparent hover:bg-muted" : "bg-tap-raised border-border hover:bg-muted")
  }><Text class={"text-sm " + (props.primary ? "text-primary-foreground" : props.active ? "text-accent-foreground" : props.danger ? "text-tap-danger" : "text-foreground")}>{props.label}</Text></Button>;
}

export function PageHead(props: { title: string; children?: import("nsh").JSX.Element }) {
  return <View class={line + " min-h-[56px] justify-between border-b border-border px-4 py-2"}><Text class="text-xl font-semibold text-foreground">{props.title}</Text><View class={line}>{props.children}</View></View>;
}

export function Field(props: { label: string; value: string; onChange: (value: string) => void; testID?: string; onSubmit?: () => void }) {
  return <View class="gap-1"><Text class={caption}>{props.label}</Text><Input testID={props.testID} accessibilityLabel={props.label} class={field} value={props.value} onChange={e => props.onChange(e.value)} onSubmit={props.onSubmit} /></View>;
}
