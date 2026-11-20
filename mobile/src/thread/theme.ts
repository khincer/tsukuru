// The thread screens' colours: design.md §4, the same tokens as web/src/styles.css (light only, as
// on web). One accent, for a waiting or working agent and the region that waits on the operator.
export const color = {
  canvas: "#F5F3EE",
  surface: "#FBFAF7",
  surface2: "#EFEEE9",
  border: "#D8D5CE",
  text: "#20201E",
  muted: "#6E6B64",
  subtle: "#9A968D",
  accent: "#B6533C",
  // the lanes' working bar: a neutral, about 4:1 on the surface, so it reads without the accent
  work: "#7D7970",
  // a fault or a high risk, in ink: above 4.5:1 on the surface
  delInk: "#9A4430",
} as const;

export const MONO = "monospace";
