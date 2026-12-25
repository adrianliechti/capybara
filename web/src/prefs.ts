// What somebody prefers on this device. A browser can refuse to store it, and
// then it lasts as long as the page.
export type Pref = "theme" | "sidebar";

export const prefKey = (key: Pref) => `capybara-${key}`;

export function readPref(key: Pref): string | null {
  try {
    return localStorage.getItem(prefKey(key));
  } catch {
    return null;
  }
}

export function writePref(key: Pref, value: string | null) {
  try {
    if (value === null) localStorage.removeItem(prefKey(key));
    else localStorage.setItem(prefKey(key), value);
  } catch {
    // It lasts as long as the page.
  }
}
