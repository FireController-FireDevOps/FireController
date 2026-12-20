// Tests match selectors and declarations in the CSS source. The sources are
// Prettier-formatted, so compare them in a compact form.
export function compactCss(source: string): string {
  return source
    .replace(/[\t\n\f\r ]+/g, ' ')
    .replace(/[\t\n\f\r ]*([{};,>+~])[\t\n\f\r ]*/g, '$1')
    .replace(/:[\t\n\f\r ]+/g, ':')
    .replace(/@media[\t\n\f\r ]*\(/g, '@media(')
    .replace(/;}/g, '}')
    .replace(/([\t\n\f\r :,(-])0\.(\d)/g, '$1.$2')
    .replace(/\([\t\n\f\r ]+/g, '(')
    .replace(/[\t\n\f\r ]+\)/g, ')')
    .replace(/[\t\n\f\r ]*!important/g, '!important')
    .replace(/\[([a-z-]+)([*^$|~]?=)["']([^"'\]]+)["']\]/g, '[$1$2$3]')
    .replace(/^[\t\n\f\r ]+|[\t\n\f\r ]+$/g, '');
}
