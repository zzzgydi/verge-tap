import { Image, View, createMotion, effect, reduceMotion, type ImageAsset, type MotionSpec } from "nsh";
import "./assets/icons/LICENSE?url";
import network from "./assets/icons/network.svg";
import networkTop from "./assets/icons/network-top.svg";
import networkLinks from "./assets/icons/network-links.svg";
import networkBottom from "./assets/icons/network-bottom.svg";
import layers from "./assets/icons/layers.svg";
import layersBottom from "./assets/icons/layers-bottom.svg";
import layersMid from "./assets/icons/layers-mid.svg";
import layersTop from "./assets/icons/layers-top.svg";
import settings from "./assets/icons/settings.svg";
import signalHigh from "./assets/icons/signal-high.svg";
import signalB0 from "./assets/icons/signal-b0.svg";
import signalB1 from "./assets/icons/signal-b1.svg";
import signalB2 from "./assets/icons/signal-b2.svg";
import signalB3 from "./assets/icons/signal-b3.svg";
import pause from "./assets/icons/pause.svg";
import pauseLeft from "./assets/icons/pause-left.svg";
import pauseRight from "./assets/icons/pause-right.svg";
import play from "./assets/icons/play.svg";
import copy from "./assets/icons/copy.svg";
import copyBack from "./assets/icons/copy-back.svg";
import copyFront from "./assets/icons/copy-front.svg";
import check from "./assets/icons/check.svg";
import plus from "./assets/icons/plus.svg";
import search from "./assets/icons/search.svg";
import trash from "./assets/icons/trash.svg";
import trashBin from "./assets/icons/trash-bin.svg";
import trashLid from "./assets/icons/trash-lid.svg";
import locateFixed from "./assets/icons/locate-fixed.svg";
import locateRing from "./assets/icons/locate-ring.svg";
import locateDot from "./assets/icons/locate-dot.svg";
import inbox from "./assets/icons/inbox.svg";
import folder from "./assets/icons/folder.svg";
import fileText from "./assets/icons/file-text.svg";
import table from "./assets/icons/table.svg";
import arrowUp from "./assets/icons/arrow-up.svg";
import arrowDown from "./assets/icons/arrow-down.svg";
import arrowRight from "./assets/icons/arrow-right.svg";
import rotateCw from "./assets/icons/rotate-cw.svg";
import sliders from "./assets/icons/sliders.svg";
import slidersTop from "./assets/icons/sliders-top.svg";
import slidersBottom from "./assets/icons/sliders-bottom.svg";
import globe from "./assets/icons/globe.svg";
import globeFrame from "./assets/icons/globe-frame.svg";
import globeMeridians from "./assets/icons/globe-meridians.svg";
import bot from "./assets/icons/bot.svg";
import botHead from "./assets/icons/bot-head.svg";
import botAntenna from "./assets/icons/bot-antenna.svg";
import botEyes from "./assets/icons/bot-eyes.svg";
import palette from "./assets/icons/palette.svg";
import paletteBody from "./assets/icons/palette-body.svg";
import paletteDot0 from "./assets/icons/palette-dot-0.svg";
import paletteDot1 from "./assets/icons/palette-dot-1.svg";
import paletteDot2 from "./assets/icons/palette-dot-2.svg";
import shieldCheck from "./assets/icons/shield-check.svg";
import shieldCheckShell from "./assets/icons/shield-check-shell.svg";
import shieldCheckMark from "./assets/icons/shield-check-mark.svg";
import pencil from "./assets/icons/pencil.svg";
import moreHorizontal from "./assets/icons/more-horizontal.svg";
import moreD0 from "./assets/icons/more-d0.svg";
import moreD1 from "./assets/icons/more-d1.svg";
import moreD2 from "./assets/icons/more-d2.svg";
import file from "./assets/icons/file.svg";
import frame from "./assets/icons/frame.svg";
import x from "./assets/icons/x.svg";
import circleAlert from "./assets/icons/circle-alert.svg";
import circleCheck from "./assets/icons/circle-check.svg";
import ban from "./assets/icons/ban.svg";
import redo from "./assets/icons/redo.svg";
import squareTerminal from "./assets/icons/square-terminal.svg";

// Kubai Line Outline 1.5pt geometry & multi-part micro-motion presets.
// See assets/icons/LICENSE for attribution and the upstream MIT license.
const icons = {
  network,
  layers,
  settings,
  "signal-high": signalHigh,
  pause,
  play,
  copy,
  check,
  plus,
  search,
  trash,
  "locate-fixed": locateFixed,
  inbox,
  folder,
  "file-text": fileText,
  table,
  "arrow-up": arrowUp,
  "arrow-down": arrowDown,
  "arrow-right": arrowRight,
  "rotate-cw": rotateCw,
  sliders,
  globe,
  bot,
  palette,
  "shield-check": shieldCheck,
  pencil,
  "more-horizontal": moreHorizontal,
  file,
  frame,
  x,
  "circle-alert": circleAlert,
  "circle-check": circleCheck,
  ban,
  redo,
  "square-terminal": squareTerminal,
} satisfies Record<string, ImageAsset>;

export type IconName = keyof typeof icons;
export type IconTone =
  | "foreground"
  | "muted-foreground"
  | "primary-foreground"
  | "accent-foreground"
  | "tap-danger"
  | "tap-green"
  | "tap-warning";

type IconLayer = {
  src: ImageAsset;
  origin?: string;
  spec?: MotionSpec;
};

const subtleBounce: MotionSpec = {
  duration: 380,
  easing: "easeOut",
  keyframes: { translateY: [0, -1.2, 0.25, 0], scale: [1, 1.04, 0.99, 1] },
};

const animatedLayers: Partial<Record<IconName, IconLayer[]>> = {
  network: [
    { src: networkTop, spec: { duration: 420, easing: "easeInOut", keyframes: { opacity: [1, 0.3, 1], translateY: [0, -0.7, 0] } } },
    { src: networkLinks, spec: { duration: 420, delay: 95, easing: "easeInOut", keyframes: { opacity: [1, 0.3, 1] } } },
    { src: networkBottom, spec: { duration: 420, delay: 190, easing: "easeInOut", keyframes: { opacity: [1, 0.3, 1], translateY: [0, 0.6, 0] } } },
  ],
  layers: [
    { src: layersBottom },
    { src: layersMid, spec: { duration: 420, easing: "easeOut", keyframes: { translateY: [0, -0.9, 0.2, 0] } } },
    { src: layersTop, spec: { duration: 440, easing: "easeOut", keyframes: { translateY: [0, -1.9, 0.35, 0] } } },
  ],
  settings: [
    { src: settings, origin: "center", spec: { duration: 540, easing: "easeOut", keyframes: { rotate: [0, 98, 87, 91, 90] } } },
  ],
  sliders: [
    { src: slidersTop, spec: { duration: 480, easing: "easeInOut", keyframes: { translateX: [0, -2.0, 0.35, 0] } } },
    { src: slidersBottom, spec: { duration: 480, easing: "easeInOut", keyframes: { translateX: [0, 2.0, -0.35, 0] } } },
  ],
  "shield-check": [
    { src: shieldCheckShell, origin: "center", spec: { duration: 420, easing: "easeOut", keyframes: { scale: [1, 1.07, 0.98, 1], translateY: [0, -0.7, 0.15, 0] } } },
    { src: shieldCheckMark, origin: "center", spec: { duration: 420, delay: 50, easing: "easeOut", keyframes: { opacity: [0.35, 1, 1], scale: [0.72, 1.16, 0.97, 1] } } },
  ],
  globe: [
    { src: globeFrame, origin: "center", spec: { duration: 560, easing: "easeInOut", keyframes: { scale: [1, 1.04, 1] } } },
    { src: globeMeridians, origin: "center", spec: { duration: 640, easing: "easeInOut", keyframes: { scaleX: [1, 0.22, -1, -0.22, 1] } } },
  ],
  bot: [
    { src: botHead, origin: "50% 60%", spec: { duration: 460, easing: "easeOut", keyframes: { rotate: [0, -4, 3, -1, 0] } } },
    { src: botAntenna, origin: "50% 35%", spec: { duration: 520, easing: "easeOut", keyframes: { rotate: [0, -11, 8, -3, 0] } } },
    { src: botEyes, origin: "50% 58%", spec: { duration: 440, easing: "easeInOut", keyframes: { scaleY: [1, 0.12, 1, 0.12, 1] } } },
  ],
  palette: [
    { src: paletteBody, origin: "center", spec: { duration: 480, easing: "easeOut", keyframes: { rotate: [0, -8, 4, 0] } } },
    { src: paletteDot0, origin: "30% 52%", spec: { duration: 360, easing: "easeInOut", keyframes: { opacity: [1, 0.25, 1], scale: [1, 1.25, 1] } } },
    { src: paletteDot1, origin: "38% 34%", spec: { duration: 360, delay: 100, easing: "easeInOut", keyframes: { opacity: [1, 0.25, 1], scale: [1, 1.25, 1] } } },
    { src: paletteDot2, origin: "58% 32%", spec: { duration: 360, delay: 200, easing: "easeInOut", keyframes: { opacity: [1, 0.25, 1], scale: [1, 1.25, 1] } } },
  ],
  plus: [
    { src: plus, origin: "center", spec: { duration: 440, easing: "easeOut", keyframes: { rotate: [0, 98, 88, 90] } } },
  ],
  "rotate-cw": [
    { src: rotateCw, origin: "center", spec: { duration: 640, easing: "easeOut", keyframes: { rotate: [0, 360], scale: [1, 0.92, 1] } } },
  ],
  redo: [
    { src: redo, origin: "45% 60%", spec: { duration: 440, easing: "easeOut", keyframes: { rotate: [0, 26, -5, 0] } } },
  ],
  trash: [
    { src: trashBin },
    { src: trashLid, origin: "85% 22%", spec: { duration: 420, easing: "easeOut", keyframes: { translateY: [0, -1.6, -1.0, 0], rotate: [0, -13, -8, 0] } } },
  ],
  copy: [
    { src: copyBack, spec: { duration: 380, easing: "easeOut", keyframes: { translateX: [0, -0.9, 0], translateY: [0, -0.9, 0] } } },
    { src: copyFront, spec: { duration: 380, easing: "easeOut", keyframes: { translateX: [0, 0.9, 0], translateY: [0, 0.9, 0] } } },
  ],
  play: [
    { src: play, spec: { duration: 380, easing: "easeOut", keyframes: { translateX: [0, 1.4, -0.2, 0] } } },
  ],
  pause: [
    { src: pauseLeft, origin: "center", spec: { duration: 380, easing: "easeOut", keyframes: { scaleY: [1, 0.78, 1.04, 1] } } },
    { src: pauseRight, origin: "center", spec: { duration: 380, delay: 90, easing: "easeOut", keyframes: { scaleY: [1, 0.78, 1.04, 1] } } },
  ],
  "locate-fixed": [
    { src: locateRing, origin: "center", spec: { duration: 520, easing: "easeOut", keyframes: { rotate: [0, 96, 88, 90] } } },
    { src: locateDot, origin: "center", spec: { duration: 400, easing: "easeOut", keyframes: { scale: [1, 1.45, 0.92, 1] } } },
  ],
  search: [
    { src: search, origin: "center", spec: { duration: 480, easing: "easeInOut", keyframes: { translateX: [0, 0.85, 0, -0.85, 0], translateY: [0, -0.65, -1.0, -0.65, 0] } } },
  ],
  check: [
    { src: check, origin: "center", spec: { duration: 360, easing: "easeOut", keyframes: { scale: [1, 1.18, 0.95, 1] } } },
  ],
  x: [
    { src: x, origin: "center", spec: { duration: 360, easing: "easeOut", keyframes: { rotate: [0, -14, 9, 0] } } },
  ],
  folder: [
    { src: folder, origin: "50% 85%", spec: { duration: 400, easing: "easeOut", keyframes: { translateY: [0, -1.1, 0.2, 0], scaleY: [1, 0.93, 1.03, 1] } } },
  ],
  "arrow-down": [
    { src: arrowDown, spec: { duration: 380, easing: "easeOut", keyframes: { translateY: [0, 1.6, -0.3, 0] } } },
  ],
  "arrow-up": [
    { src: arrowUp, spec: { duration: 380, easing: "easeOut", keyframes: { translateY: [0, -1.6, 0.3, 0] } } },
  ],
  "arrow-right": [
    { src: arrowRight, spec: { duration: 380, easing: "easeOut", keyframes: { translateX: [0, 1.6, -0.3, 0] } } },
  ],
  "signal-high": [
    { src: signalB0, spec: { duration: 360, easing: "easeInOut", keyframes: { opacity: [1, 0.28, 1] } } },
    { src: signalB1, spec: { duration: 360, delay: 90, easing: "easeInOut", keyframes: { opacity: [1, 0.28, 1] } } },
    { src: signalB2, spec: { duration: 360, delay: 180, easing: "easeInOut", keyframes: { opacity: [1, 0.28, 1] } } },
    { src: signalB3, spec: { duration: 360, delay: 270, easing: "easeInOut", keyframes: { opacity: [1, 0.28, 1] } } },
  ],
  "more-horizontal": [
    { src: moreD0, spec: { duration: 340, easing: "easeInOut", keyframes: { opacity: [1, 0.28, 1], translateY: [0, -0.9, 0] } } },
    { src: moreD1, spec: { duration: 340, delay: 80, easing: "easeInOut", keyframes: { opacity: [1, 0.28, 1], translateY: [0, -0.9, 0] } } },
    { src: moreD2, spec: { duration: 340, delay: 160, easing: "easeInOut", keyframes: { opacity: [1, 0.28, 1], translateY: [0, -0.9, 0] } } },
  ],
  pencil: [
    { src: pencil, origin: "20% 85%", spec: { duration: 420, easing: "easeOut", keyframes: { rotate: [0, -10, 7, -3, 0], translateX: [0, 0.6, 0] } } },
  ],
};

function layersFor(name: IconName): IconLayer[] {
  return animatedLayers[name] ?? [{ src: icons[name], origin: "center", spec: subtleBounce }];
}

const SLOTS = [0, 1, 2, 3] as const;

function AnimatedIcon(props: { name: IconName; tone?: IconTone; size?: number; trigger: number }) {
  const layerMotions = SLOTS.map(() => createMotion());
  let lastTrigger = 0;
  let lastName: IconName | undefined;

  effect(() => {
    const name = props.name;
    const tick = props.trigger;
    const switched = lastName !== undefined && lastName !== name;
    lastName = name;
    if (switched) {
      for (const motion of layerMotions) motion.reset();
    }
    if (tick === lastTrigger && !switched) return;
    lastTrigger = tick;
    if (tick <= 0 || reduceMotion()) return;
    const parts = layersFor(name);
    parts.forEach((part, index) => {
      if (part.spec) void layerMotions[index].play(part.spec);
    });
  });

  const dimension = () => props.size ?? 16;
  const tint = () => "tint-" + (props.tone ?? "muted-foreground");

  return (
    <View class="shrink-0" style={{ width: dimension(), height: dimension() }}>
      {SLOTS.map(index => {
        const part = () => layersFor(props.name)[index];
        return part() ? (
          <Image
            accessible={false}
            src={part()!.src}
            fadeDuration={0}
            class={"absolute inset-0 " + tint()}
            style={{
              width: dimension(),
              height: dimension(),
              transformOrigin: part()!.origin ?? "center",
              ...layerMotions[index].style,
            }}
          />
        ) : null;
      })}
    </View>
  );
}

export function Icon(props: { name: IconName; tone?: IconTone; size?: number; trigger?: number }) {
  if (props.trigger !== undefined) {
    return <AnimatedIcon name={props.name} tone={props.tone} size={props.size} trigger={props.trigger} />;
  }
  return (
    <Image
      accessible={false}
      src={icons[props.name]}
      fadeDuration={0}
      class={"shrink-0 tint-" + (props.tone ?? "muted-foreground")}
      style={{ width: props.size ?? 16, height: props.size ?? 16 }}
    />
  );
}
