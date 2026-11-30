// Signed-in user and colour theme, shared by all components.
import type { User } from './api';

type Theme = 'light' | 'dark';
const THEME_KEY = 'arilbox-theme';

class Session {
  user = $state<User | null>(null);
  /** True when the user was sent to the login page by an expired session. */
  expired = $state(false);
  theme = $state<Theme>('light');

  initTheme(): void {
    const saved = localStorage.getItem(THEME_KEY);
    const prefersDark = window.matchMedia('(prefers-color-scheme: dark)').matches;
    this.theme = saved === 'dark' || saved === 'light' ? saved : prefersDark ? 'dark' : 'light';
    document.documentElement.dataset.theme = this.theme;
  }

  toggleTheme(): void {
    this.theme = this.theme === 'dark' ? 'light' : 'dark';
    localStorage.setItem(THEME_KEY, this.theme);
    document.documentElement.dataset.theme = this.theme;
  }
}

export const session = new Session();
