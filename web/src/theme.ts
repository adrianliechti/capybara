import { prefKey, readPref, writePref } from "./prefs";

export type Theme = "system" | "light" | "dark";

const system = window.matchMedia("(prefers-color-scheme: dark)");

export function storedTheme(): Theme {
  const theme = readPref("theme");
  return theme === "light" || theme === "dark" ? theme : "system";
}

export function setTheme(theme: Theme) {
  writePref("theme", theme === "system" ? null : theme);
  apply(theme);
}

function apply(theme = storedTheme()) {
  const dark = theme === "dark" || (theme === "system" && system.matches);
  document.documentElement.classList.toggle("dark", dark);
  document.documentElement.style.colorScheme = dark ? "dark" : "light";
  document.querySelector('meta[name="theme-color"]')?.setAttribute("content", dark ? "#101010" : "#f5f5f5");
}

apply();
system.addEventListener("change", () => apply());
window.addEventListener("storage", (e) => {
  if (e.key === prefKey("theme")) apply(); // another window changed it
});
