// All user-visible text goes through t() (CLAUDE.md "UI text and languages").
// v1 ships English only; other languages would add more JSON files here.
import en from '../i18n/en.json';

export type Messages = Record<string, string>;

const messages: Messages = en;

/** Params replace {name} placeholders. A missing key returns the key itself. */
export function t(key: string, params: Record<string, string | number> = {}): string {
  const template = messages[key];
  if (template === undefined) {
    return key;
  }
  return template.replace(/\{(\w+)\}/g, (whole, name: string) =>
    name in params ? String(params[name]) : whole,
  );
}

/** Reports whether a translation exists for key. */
export function has(key: string): boolean {
  return key in messages;
}
