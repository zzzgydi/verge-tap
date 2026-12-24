import { Image, type ImageAsset } from "nsh";
import "./assets/icons/LICENSE?url";
import network from "./assets/icons/network.svg";
import layers from "./assets/icons/layers.svg";
import settings from "./assets/icons/settings.svg";
import signalHigh from "./assets/icons/signal-high.svg";
import pause from "./assets/icons/pause.svg";
import play from "./assets/icons/play.svg";
import copy from "./assets/icons/copy.svg";
import check from "./assets/icons/check.svg";
import plus from "./assets/icons/plus.svg";
import search from "./assets/icons/search.svg";
import trash from "./assets/icons/trash.svg";
import locateFixed from "./assets/icons/locate-fixed.svg";
import inbox from "./assets/icons/inbox.svg";
import folder from "./assets/icons/folder.svg";
import fileText from "./assets/icons/file-text.svg";
import table from "./assets/icons/table.svg";
import arrowUp from "./assets/icons/arrow-up.svg";
import arrowDown from "./assets/icons/arrow-down.svg";
import arrowRight from "./assets/icons/arrow-right.svg";
import rotateCw from "./assets/icons/rotate-cw.svg";
import sliders from "./assets/icons/sliders.svg";
import globe from "./assets/icons/globe.svg";
import bot from "./assets/icons/bot.svg";
import palette from "./assets/icons/palette.svg";
import file from "./assets/icons/file.svg";
import frame from "./assets/icons/frame.svg";
import x from "./assets/icons/x.svg";
import circleAlert from "./assets/icons/circle-alert.svg";
import circleCheck from "./assets/icons/circle-check.svg";
import ban from "./assets/icons/ban.svg";
import redo from "./assets/icons/redo.svg";
import squareTerminal from "./assets/icons/square-terminal.svg";

// Kubai Line Outline geometry exported from Verge's 1.5-point SVG renderer.
// See assets/icons/LICENSE for attribution and the upstream license.
const icons = {
  network, layers, settings, "signal-high": signalHigh, pause, play, copy, check, plus, search, trash,
  "locate-fixed": locateFixed, inbox, folder, "file-text": fileText, table, "arrow-up": arrowUp, "arrow-down": arrowDown, "arrow-right": arrowRight, "rotate-cw": rotateCw, sliders, globe,
  bot, palette, file, frame, x, "circle-alert": circleAlert, "circle-check": circleCheck, ban, redo, "square-terminal": squareTerminal,
} satisfies Record<string, ImageAsset>;

export type IconName = keyof typeof icons;
export type IconTone = "foreground" | "muted-foreground" | "primary-foreground" | "accent-foreground" | "tap-danger" | "tap-green" | "tap-warning";

export function Icon(props: { name: IconName; tone?: IconTone; size?: number }) {
  return <Image accessible={false} src={icons[props.name]} fadeDuration={0} class={"shrink-0 tint-" + (props.tone ?? "muted-foreground")}
    style={{ width: props.size ?? 16, height: props.size ?? 16 }} />;
}
