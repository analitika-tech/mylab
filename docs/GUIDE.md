# mylab design guide

This is the design system of mylab's web UI: the tokens, components and patterns that pages are made of, and the rules for using them. [DESIGN §13](DESIGN.md#13-web-ui) says how the UI is built and served.

- **Where it is:** [`internal/web/app.css`](../internal/web/app.css) holds the tokens and the components' classes. The templ components are in [`components.templ`](../internal/web/components.templ), the icons in [`icons.go`](../internal/web/icons.go), and the frame of every page in [`layout.templ`](../internal/web/layout.templ).
- **Where to see it:** in development, the master serves `/styleguide`, which shows every token, component and pattern. The theme switch in its header shows them in both themes.
- **Rules and colors:** IBM's [Carbon Design System](https://www.carbondesignsystem.com) v11 sets the rules: sizes, spacing, type, and how each component looks in each state. The colors are [Tokyo Night](https://github.com/tokyo-night/tokyo-night-vscode-theme)'s, dark and light, layered as VS Code layers them. [Deviations from Carbon](#deviations-from-carbon) lists where the two part, and why.

A change to the design system updates this guide and `/styleguide` in the same PR (DESIGN §12).

## Principles

- **Tokens, not values.** Pages use the tokens' classes, such as `bg-surface` and `text-muted`, never a hex value or an arbitrary value such as `bg-[#fff]`. app.css removes Tailwind's own colors, radii and type scale, so `bg-blue-500`, `rounded-lg` and `text-sm` don't exist.
- **Components, then utilities.** Pages are built from the components below, and laid out with Tailwind's layout utilities: flex, grid, gaps, padding and widths. What pages repeat becomes a component, in app.css or in templ, and goes on `/styleguide`.
- **Both themes.** Every color token has a light and a dark value, so a page that uses only tokens works in both. Check every change in both.
- **The server renders.** Links navigate and forms post. A page gets a script only for what a form can't do, as a web component ([Scripts](#scripts)). The styles need JavaScript, since the browser build compiles them (DESIGN §13).
- **Accessible:** WCAG 2.2 at level AA. Contrast is checked by a test, and no state rests on color alone. See [Accessibility](#accessibility).
- **Carbon's voice:** sentence case for titles, labels, table headers and buttons ("Send invite", not "Send Invite"). Buttons start with a verb.

## Colors

### Tokens

Each color is a token in app.css's `@theme`, written `light-dark(<light>, <dark>)`, and the page's theme picks one of the two ([Themes](#themes)). Tailwind makes each token's utilities for every color property, such as `bg-page`, `text-fg`, `border-line` and `outline-accent`. An opacity modifier mixes it with what's under it: `bg-danger/10` is `danger` at 10%.

| Token | Light | Dark | Use | Carbon |
| --- | --- | --- | --- | --- |
| `page` | `#e6e7ed` | `#1a1b26` | the page's background | `$background` |
| `surface` | `#d6d8df` | `#16161e` | panels, the header and the side navigation, which sit on the page | `$layer-01` |
| `field` | `#e6e7ed` | `#14141b` | the fill of fields | `$field-01` |
| `hover` | `#e1e2e8` | `#202330` | what the pointer is over: table rows, ghost buttons, the header's actions, the side navigation's links, the theme switch; and the current page's link | `$background-hover`, `$layer-hover-01` |
| `line` | `#c1c2c7` | `#363b54` | borders between things, and the fill of table headers and tags | `$border-subtle-01`, `$layer-accent-01`, `$tag-background-gray` |
| `line-strong` | `#707280` | `#787c99` | a field's bottom border | `$border-strong-01` |
| `fg` | `#343b58` | `#a9b1d6` | text and icons, and the theme switch's outline and pressed button | `$text-primary`, `$icon-primary`, `$border-inverse`, `$layer-selected-inverse` |
| `muted` | `#5c5e63` | `#959cbd` | secondary text: labels, helper text, placeholders, table cells, and the links of the header and the side navigation | `$text-secondary`, `$text-helper`, `$text-placeholder` |
| `accent` | `#2959aa` | `#7aa2f7` | focus outlines, the bar of the current page's link, ghost buttons, links | `$focus`, `$link-primary`, `$border-interactive` |
| `button` | `#2959aa` | `#3d59a1` | primary buttons | `$button-primary` |
| `button-secondary` | `#707280` | `#3b3e52` | secondary buttons | `$button-secondary` |
| `white` | `#fff` | `#fff` | text on buttons | `$text-on-color` |
| `danger` | `#8c4351` | `#f7768e` | errors, invalid fields, failed states, destructive actions | `$support-error`, `$text-error`, `$button-danger-secondary` |
| `warning` | `#815513` | `#e0af68` | states that need attention | `$support-warning` |
| `success` | `#385f0d` | `#9ece6a` | states that ended well | `$support-success` |
| `info` | `#0f4b6e` | `#7dcfff` | information, and states that wait or are under way | `$support-info` |

- **Layers** are VS Code's: a panel is darker than the page in both themes, as VS Code's side bar is darker than its editor. Carbon's dark themes go the other way: each layer is lighter than the one under it.
- **Fields** in light are the page's color, so a field on the page shows only its bottom border. Forms sit on panels ([Forms](#forms)).

### Where they come from

Each token takes the color that Tokyo Night (dark) and Tokyo Night Light give the same job in VS Code:

| Token | Tokyo Night | Tokyo Night Light |
| --- | --- | --- |
| `page` | `editor.background` | `editor.background` |
| `surface` | `sideBar.background`, `panel.background` | `sideBar.background`, `activityBar.background`, `editorWidget.background` |
| `field` | `input.background` | `input.background` |
| `hover` | `toolbar.hoverBackground` | `list.hoverBackground` |
| `line` | `editorLineNumber.foreground` | `input.border`, `sideBar.border` |
| `line-strong` | `foreground` | `descriptionForeground` |
| `fg` | `editor.foreground` | `terminal.foreground` |
| `muted` | adjusted, below | adjusted, below |
| `accent` | `terminal.ansiBlue` | `textLink.foreground`, `terminal.ansiBlue` |
| `button` | `button.background`, without its alpha | `button.background`, without its alpha |
| `button-secondary` | `button.secondaryBackground` | `button.secondaryBackground` |
| `danger` | `terminal.ansiRed` | `terminal.ansiRed` |
| `warning` | `editorWarning.foreground`, `terminal.ansiYellow` | adjusted, below |
| `success` | strings | strings |
| `info` | `terminal.ansiCyan`, imports and object properties | imports and object properties |

- "Strings" and "imports and object properties" are the colors that the themes give that code.
- Light `fg` is `terminal.foreground`, `#343b58`. `editor.foreground` is `#343b59`, one step away.
- `button.background` is `#3d59a1dd` in dark and `#2959aadd` in light. The tokens drop the alpha, so that a button's color doesn't depend on what's under it.

Three of the themes' colors fell short of 4.5:1 as text on some background, so the tokens adjust them:

| Token | The theme's color | Its lowest contrast | The token | Its lowest contrast |
| --- | --- | --- | --- | --- |
| dark `muted` | `#787c99`, `foreground` | 3.82 on `hover` | `#959cbd`, lighter, the same hue | 5.78 on `hover` |
| light `muted` | `#707280`, `descriptionForeground` | 3.35 on `surface` | `#5c5e63`, darker and grayer | 4.56 on `surface` |
| light `warning` | `#8f5e15`, `editorWarning.foreground` | 3.90 on `surface` | `#815513`, darker, the same hue | 4.55 on `surface` |

### Contrast

[`contrast_test.go`](../internal/web/contrast_test.go) checks the pairs below, in both themes, against WCAG 2.2's level AA: 4.5:1 for text (1.4.3), and 3:1 for what shows a component or its state, such as a field's border or an icon (1.4.11).

Text on each background, on `page` · `surface` · `field` · `hover`:

| Text | Light | Dark |
| --- | --- | --- |
| `fg` | 8.90 · 7.71 · 8.90 · 8.49 | 8.10 · 8.52 · 8.68 · 7.40 |
| `muted` | 5.26 · 4.56 · 5.26 · 5.02 | 6.32 · 6.65 · 6.78 · 5.78 |
| `accent` | 5.48 · 4.75 · 5.48 · 5.23 | 6.79 · 7.14 · 7.28 · 6.20 |
| `danger` | 5.60 · 4.86 · 5.60 · 5.35 | 6.46 · 6.80 · 6.93 · 5.90 |
| `warning` | 5.25 · 4.55 · 5.25 · 5.01 | 8.55 · 8.99 · 9.17 · 7.81 |
| `success` | 6.05 · 5.25 · 6.05 · 5.78 | 9.35 · 9.84 · 10.03 · 8.55 |
| `info` | 7.56 · 6.55 · 7.56 · 7.21 | 9.96 · 10.48 · 10.69 · 9.10 |

The other pairs:

| Pair | Where | Light | Dark | Needs |
| --- | --- | --- | --- | --- |
| `fg` on `line` | tags and table headers | 6.17 | 5.21 | 4.5 |
| `white` on `button` | primary buttons | 6.77 | 6.68 | 4.5 |
| `white` on `button-secondary` | secondary buttons | 4.76 | 10.52 | 4.5 |
| `page` on `fg` | a switch's selected item, and a checked checkbox's checkmark | 8.90 | 8.10 | 4.5 |
| `page` on `danger` | a danger ghost button under the pointer | 5.60 | 6.46 | 4.5 |
| `line-strong` on `field` and on `surface` | a field's bottom border | 3.86, 3.35 | 4.49, 4.40 | 3 |
| `fg` on a notice, on the page and on a panel | a notice's text | 7.57, 6.64 at least | 6.56, 7.03 at least | 4.5 |
| a notice's color on the notice, on the page and on a panel | a notice's icon | 4.58, 4.02 at least | 5.59, 5.90 at least | 3 |
| `accent`, `warning` and `danger` on `line`, `surface` and `page` | a usage bar's fill, on its track and around it ([Vitals](#vitals)) | 3.64 at least | 4.15 at least | 3 |
| `accent` on `field` | the CPU chart's line | 5.48 | 7.28 | 3 |

- **A notice's background** is its color at 10% over the page or the panel, which the test computes as browsers do.
- **A checkbox's border** is `fg`, on `surface` or `page`, which the text table checks: 7.71 and 8.90 in light, 8.52 and 8.10 in dark, where it needs 3. So are a radio button's border and its dot.
- **Hovered buttons** are darker than the buttons, so their text has more contrast. The browser mixes their color, so the test doesn't check it: white has 9.17 on a hovered primary button and 6.82 on a secondary one in light, and 9.08 and 13.02 in dark.
- **Not checked:** `hover` against what's under it (1.05 to 1.15) and panels' borders (`line` on `page`, 1.44 and 1.55). WCAG asks neither hover states nor decorative borders to contrast.
- **`white` on dark `danger`** is 2.65, which is why there's no solid danger button ([Deviations](#deviations-from-carbon)).

## Type

IBM Plex Sans is the UI's typeface, and IBM Plex Mono is for what's read character by character: IDs, tokens and timestamps. The type tokens are Carbon's, by Carbon's names, with its sizes, line heights and letter spacing:

| Class | Size / line height | Use |
| --- | --- | --- |
| `text-heading-04` | 28 / 36px | the page's title, its one `h1` |
| `text-heading-03` | 20 / 28px | section titles, `h2` |
| `text-heading-compact-01` | 14 / 18px, semibold | table headers, notices' titles, the titles of a form's groups, such as a role's permissions', the product's name in the header, the side navigation's links, and the project switcher's project |
| `text-body-01` | 14 / 20px | running text; the page's default |
| `text-body-compact-01` | 14 / 18px | fields, checkboxes' labels, buttons, tables, notices and the header's actions |
| `text-label-01` | 12 / 16px | labels, helper text, errors, tags, the side navigation's section titles, and the project switcher's label |
| `font-mono text-code-02` | 14 / 20px | timestamps and IDs in tables, and permissions' names |
| `font-mono text-code-01` | 12 / 16px | tokens and IDs in small print |

- **Weights:** 400 and 600 (`font-semibold`), which are all that's vendored. Emphasis is `font-semibold`. `font-bold` asks for 700, which isn't vendored, so the browser shows 600 anyway.
- **Characters:** the fonts' Latin1 and Latin2 subsets cover Western and Central European text, with č, ć, đ, š and ž, and the dashes, quotes, ellipsis and bullet. Other characters, such as arrows, come from the system's fonts, and look it.
- **An empty value** in a table is an em dash, "—", unless "—" could be the value itself, as a variable's could ([Tables](#tables)).

## Sizes and spacing

Carbon's sizes sit on an 8px grid, and Tailwind's spacing step is 4px, so `h-6` is 24px, `h-8` 32px, `h-10` 40px and `h-12` 48px.

| What | Height | Class |
| --- | --- | --- |
| the header, and its name and actions | 48px; the header grows when its contents wrap | `min-h-12`; `h-12` |
| the side navigation's links | 32px | `.sidenav-link` |
| the project switcher's summary | 48px | `.sidenav-switcher` |
| buttons | 48px; small ones 32px | `.btn`; `.btn-sm` |
| fields | 40px; text areas as tall as their rows | `.field` |
| checkboxes | 16px, in a line 20px tall | `.checkbox` |
| radio buttons | 18px, in a line 20px tall | `.radio` |
| content switchers, such as the theme switch | 32px | `.switch` |
| table headers and rows | 40px, and taller when a cell wraps | `.table` |
| tags | 24px; small ones 18px | `.tag`; `.tag-sm` |
| notices | 48px, for one line of text | `.notice` |
| icons | 16px in fields and statuses, 20px in notices | `size-4`, `size-5` |

Carbon's spacing scale is 2, 4, 8, 12, 16, 24, 32, 40, 48, 64, 80, 96 and 160px, which are Tailwind's `0.5`, `1`, `2`, `3`, `4`, `6`, `8`, `10`, `12`, `16`, `20`, `24` and `40`. Use those:

- **A page's content:** 32px of padding (`p-8`), and at most 896px wide (`max-w-4xl`).
- **Between a page's sections:** 48px (`space-y-12`). Within a section, between its title and its parts: 16px (`space-y-4`).
- **Forms:** 16px of padding (`p-4`), and 32px between fields (`space-y-8`). A label is 8px above its field, and helper text or an error 4px below it; `.label`, `.helper` and `.error` have those margins.
- **Inside components,** app.css uses quarter steps, such as `pl-3.25`, where a border would otherwise put a component off Carbon's measurements. Pages don't need them.

## Radius

Carbon v11 is square: boxes, fields and buttons have no radius. Tags are pills, the content switcher is rounded by 4px, checkboxes by 2px, and radio buttons are circles. Each radius token names what it's for, so that one change in app.css changes every use of it ([Carbon v12](#carbon-v12)):

| Class | Radius | Used by |
| --- | --- | --- |
| `rounded-box` | 0 | panels and notices |
| `rounded-field` | 0 | fields |
| `rounded-button` | 0 | buttons |
| `rounded-switch` | 4px | content switchers |
| `rounded-checkbox` | 2px | checkboxes |
| `rounded-radio` | a circle | radio buttons, and their dots |
| `rounded-tag` | 16px | tags |

## Icons

The icons are [Carbon's](https://www.carbondesignsystem.com/building-blocks/foundations/icons/library), from `@carbon/icons`, in [`internal/web/icons`](../internal/web/icons). `icon(name, class)`, in `icons.go`, draws one inline, with the classes that size it and color it. An icon is the color of the text unless its classes say otherwise:

```templ
@icon(iconWarningFilled, "size-4 text-danger")
```

| Icon | Drawn for | Where |
| --- | --- | --- |
| `checkmark--filled` | 16px | success notices, and the success status, such as Accepted |
| `chevron--down` | 16px | a select's arrow, and a disclosure's, which points right while it's closed, such as the audit log's filters and events |
| `chevron--sort` | 16px | the project switcher's summary, which opens on the other projects |
| `error--filled` | 16px | error notices, and the failed status |
| `settings` | 16px | Settings' link in a project's side navigation |
| `user--avatar` | 16px | the signed-in user, in the header |
| `warning--filled` | 16px | an invalid field |
| `api--key` | 32px | Join tokens' link in a project's side navigation |
| `bare-metal-server` | 32px | Servers' link in a project's side navigation |
| `book` | 32px | Docs' link in the side navigation, the platform's and a project's (UI-42) |
| `branch` | 32px | Git's link in the platform's side navigation (UI-42) |
| `checkmark` | 32px | a checked checkbox's mark |
| `close` | 32px | a drawer's close link ([Drawer](#drawer)) |
| `color-palette` | 32px | the Styleguide's link in the side navigation |
| `container-registry` | 32px | Registries' link in a project's side navigation |
| `copy` | 32px | a copy button, such as a public key's |
| `dashboard` | 32px | Overview's link in a project's side navigation |
| `edge-node` | 32px | Workers' link in a project's side navigation |
| `folders` | 32px | Projects' link in the side navigation, and Namespaces' in a Kubernetes project's |
| `group` | 32px | Users' link in the side navigation |
| `information--filled` | 32px | info notices |
| `launch` | 32px | after a link that opens an app out of mylab in a new tab, such as an Ingress's host ([Links](#links), UI-53) |
| `layers` | 32px | Stacks' link in a Swarm project's side navigation, and, in its place, Resources' in a Kubernetes project's and Containers' in a bare-metal project's |
| `network--4` | 32px | Cluster's link in a project's side navigation |
| `notebook` | 32px | Notes' links in the side navigation: the board, Platform notes and a project's Notes (UI-41) |
| `parameter` | 32px | Variables' link in the side navigation, the platform's and a project's |
| `password` | 32px | SSH keys' link in a project's side navigation |
| `pending--filled` | 32px | the pending status |
| `recently-viewed` | 32px | Audit log's link in the side navigation, the platform's and a project's, and Jobs' in a project's (UI-52), which is to take Carbon's `time` once `make web-vendor` vendors it |
| `report` | 32px | Inventory's link in a project's side navigation |
| `run` | 32px | Runs' link in a project's side navigation |
| `script` | 32px | Playbooks' link in the side navigation, the platform's and a project's |
| `subtract--alt` | 32px | the inactive status, such as Revoked |
| `terminal` | 32px | Container sessions' link in a project's side navigation |
| `user--follow` | 32px | Invites' link in the side navigation |
| `user--multiple` | 32px | Members' link in a project's side navigation |
| `user--role` | 32px | Roles' link in the side navigation |
| `warning--alt--filled` | 32px | warning notices, the warning status, such as Expired, and Alerts' link in the side navigation, the platform's (UI-40) and a project's (UI-44) |
| `webhook` | 32px | Webhooks' link in a project's side navigation |

- **Icons are decorative.** Each is `aria-hidden`, and the text beside it says what it means.
- **An icon that isn't in `icons/`** makes the page fail to render, so it answers a plain 500 rather than leave the icon out.
- **Carbon draws** some icons for 16px, and the others for 32px, which scale down. `vendor.sh` takes each from the size that Carbon draws it for.
- **vendor.sh changes them:** it removes the paths that Carbon marks `data-icon-path="inner-path"`, which are transparent, for two-color use, and turns tabs into spaces. Don't edit the files by hand.
- **To add an icon,** find its name in Carbon's library, then:
  1. add `<size>/<name>` to the `icons` list in `internal/web/vendor.sh`, where size is 16 if Carbon draws the icon for 16px and 32 if not;
  2. add a constant for it to `icons.go`, and to `iconNames`, which `/styleguide` shows;
  3. run `make web-vendor`, then `make test`: `TestIcons` checks that every name has its file, that every file has a name, and that `icon` can read each file;
  4. add it to the table above.

## Components

Components are classes in app.css's components layer, and templ components where the markup has parts of its own. Where there's a templ component, use it: `notice`, for example, sets the role and the icon, which the classes don't.

### Panel

`.panel` is a box on the page: `surface`, with a `line` border. Forms and tables sit on panels. Its padding is the content's: `p-4` for a form, none for a table.

### Fields

`.field` is Carbon's text input, and its select: filled with `field`, with a 1px `line-strong` bottom border, 16px of padding on each side, and 40px tall.

- **`.label`** goes above the field, as a `<label for>`. `.helper` goes below it, with a hint, and `.error` below it, in place of the hint, when the value is wrong. Both are tied to the field with `aria-describedby`.
- **Focus:** a 2px `accent` outline, inside the field.
- **Invalid:** `aria-invalid="true"` draws a 2px `danger` outline, and makes room at the right for the `warning--filled` icon, which the markup adds. A focused field shows the focus outline in its place.
- **Selects** are `.field` on a `<select>`, with the `chevron--down` icon in place of the browser's arrow. An invalid select has the `warning--filled` icon before the chevron.
- **Text areas** are `.field` on a `<textarea>`, as tall as their rows and 40px at least, with the same padding as a field's text. The user can drag them taller.
- **Placeholders** are `muted`, and never stand in for the label.
- **Suggestions:** a text field whose `list` names a `datalist`, such as a job's time zone, which lists the IANA time zones (UI-52), offers the list's values as the user types, in the browser's own menu, which searches them. The field takes any other value too, which the API checks.
- **Checkboxes** are `.checkbox` on an `<input type="checkbox">`, as Carbon's: a 16px box with a 1px `fg` border, rounded by 2px, which checking fills with `fg`, under the `checkmark` icon in `page`. The label is at the box's right, and toggles it too; the hint is below the label. Focus: a 2px `accent` outline, 1px outside the box. A disabled one (`checkField.disabled`), such as the server commands' Run as root where the project's settings rule it out, is at half its opacity, its label too, with the not-allowed cursor, and its hint says why.
- **Radio buttons** are `.radio` on an `<input type="radio">`, as Carbon's: an 18px circle with a 1px `fg` border, whose checked one shows an 8px `fg` dot in its middle, a span over it. The label is at the circle's right, and checks it too; the line under the label says what the choice means. Focus: a 2px `accent` outline, 1px outside the circle.

[Forms](#forms) has the markup.

### Buttons

`.btn`, with one of the kinds:

| Class | For | Looks |
| --- | --- | --- |
| `.btn-primary` | the one main action of a form or a page | `button`, with white text |
| `.btn-secondary` | the action beside it, such as Cancel | `button-secondary`, with white text |
| `.btn-ghost` | actions in a table's rows, copy buttons, and an action that a page offers besides its main one, such as Deploy revision N again under a stack's restore (UI-59) | `accent` text, no fill |
| `.btn-danger-ghost` | an action that destroys something, such as Revoke | `danger` text; under the pointer, `danger` with `page` text |

- **Size:** 48px tall, with 16px of padding on the left and 64px on the right, as Carbon's; ghost buttons have 16px on both sides. `.btn-sm` makes any of them 32px, for table rows.
- **Hover:** solid buttons darken, mixed with 15% black, and ghost buttons fill with `hover`. Hover styles apply only where the pointer can hover, `@media (hover: hover)`, so a tap on a touch screen doesn't leave them on.
- **Focus:** a 2px `accent` outline, 2px outside the button.
- **A button set** is the secondary button, then the primary one, 1px apart: `<div class="flex gap-px">`.
- **One primary button** per form or page. A button that submits nothing is `type="button"`.
- **Busy:** the button that posted a busy form ([Scripts](#scripts)) shows its `data-busy` text, such as "Probing…", in place of its own, and is `aria-disabled="true"`, with the wait cursor, until the next page loads. It keeps its colors and its focus.
- **Disabled:** a button that can't be used now, such as the server commands' Run where the project's settings refuse every command, is `disabled`, at half its opacity, with the not-allowed cursor, and the page says why beside it. WCAG asks no contrast of a disabled control. Carbon grays it instead, with tokens that the design system doesn't have.

### Links

`.link` is a link in a page's content, such as a project's name in a list: `accent` text, which is underlined under the pointer, and underlined with a 1px `accent` outline when it has the keyboard's focus, as Carbon's links are. The header and the side navigation style their own links.

**A link out of mylab,** to an app that the cluster serves, such as an Ingress's host (UI-53), opens in a new tab, `target="_blank"` with `rel="noopener noreferrer"`, so that the page it opens can't reach back to mylab's, and says so: Carbon's `launch` icon after its text, `size-4`, in a link that's `inline-flex items-center gap-1`, and, for screen readers, `sr-only` text after its own, " (opens in a new tab)". The page builds its URL from parts that it checked, never from a string as it came, with `url.URL`.

### Tags

`.tag` shows a value, such as a role, or Secret, in place of a variable's value that no page shows, or where something comes from, such as Platform for a run of a platform playbook and for a platform variable in a project, which is Overridden too when the project has its own, and Git for a playbook that git manages, with Missing from git once its file is gone (UI-42): a 24px pill of `line`, with `fg` text in `text-label-01`, which doesn't wrap. Several tags wrap as a group: `<span class="flex flex-wrap gap-1">`. `.tag-sm` makes a tag 18px tall, to sit in a line 20px tall, such as the Sensitive tag in a checkbox's label, or the You tag after the viewer's own name in a list of members.

### Statuses

`statusLabel(status, label)` shows a state: an icon in the status's color, then the label. The icon, the color and the label each say what the state is, so it doesn't rest on color alone.

```templ
@statusLabel(statusPending, "Pending")
```

| Status | Color | Icon | For | Such as |
| --- | --- | --- | --- | --- |
| `statusPending` | `info` | `pending--filled` | a state that waits or is under way | a pending invite |
| `statusSuccess` | `success` | `checkmark--filled` | a state that ended well, or that's as it should be | an accepted invite, an active user, an event that succeeded, a server's pinned host key, a registry over `https://` |
| `statusWarning` | `warning` | `warning--alt--filled` | a state that needs attention | an expired invite, a disabled user, an event that a permission denied, a server that presented another host key, a registry over `http://`, a variable that a platform playbook references and neither the project nor the platform has, vitals that are stale or unavailable, a usage bar from 80 %, a note due soon (UI-41) |
| `statusFailed` | `danger` | `error--filled` | a state that ended badly, or is critical | a failed run, an event that failed, a usage bar from 90 %, an overdue note (UI-41) |
| `statusInactive` | `muted` | `subtract--alt` | a state that nothing will change | a revoked invite, a removed user |

A page maps each of its states to one of these, and labels it with the state's name, in sentence case. Add a status only for a state that none of them means.

### Timestamps

`timestamp(t)` shows a time in UTC, to the minute, `2026-12-11 14:02`, in a `time` element whose `datetime` has the second too: `2026-12-11T14:02:37Z`. The zero time, a time that isn't set, is "—". Pages show every time in UTC, so a column of times says so in its header: "Expires (UTC)".

`relativeTime(t)` shows a time relative to now, "5 seconds ago" or "in 2 minutes", with the `relative-time` element ([Scripts](#scripts)), which keeps it up to date by itself, every second, not only when the page changes. It's `timestamp`'s `time` element, in UTC to the minute, which stays as it is without the script, with the full time in UTC, to the second, as its title, which shows on hover: `2026-12-11 14:02:37 UTC`. Use it where how long ago matters more than when, such as a run's start on a live page.

**A schedule's times,** a job's next ones (UI-52), are what a clock shows in the job's time zone, so `scheduleTimes(p)` shows each there first, with its weekday and the zone's abbreviation, which shows a change of the clocks: `Tue 2026-12-22 02:00 CET`, in `font-mono text-code-02`; then in UTC, `2026-12-22 01:00 UTC`, in `muted`, unless UTC is the job's zone; and in the viewer's own, the browser's, which the `local-time` element adds ([Scripts](#scripts)) where it shows other times than both: `Mon 2026-12-21 20:00 EST`. A line above them says which zone is which. Without the script, the times show in the job's zone and in UTC. They're the only times that the pages show in a zone other than UTC, since a schedule is its zone's wall-clock times.

The audit log ([Lists](#lists)) shows its events' times to the second, `2026-12-11 14:02:37`, since its events often share a minute, in `font-mono text-code-02` as a table's timestamps. Its filters take a date, `2026-12-11`, or a date and a time, to the minute or the second, in UTC, or an RFC 3339 time with its offset.

### Notices

`notice(kind, title)` is Carbon's inline notification, low contrast: the kind's color at 10%, a 40% border, a 3px left border in the color, and the kind's icon. The title, if there's one, is `text-heading-compact-01`, and the children are the message. One line of text makes it 48px tall.

```templ
@notice(noticeError, "Invite not sent.") {
	Fix the error below and try again.
}
```

| Kind | Color | Icon | Role | For |
| --- | --- | --- | --- | --- |
| `noticeError` | `danger` | `error--filled` | `alert` | what failed, such as a form that wasn't saved |
| `noticeWarning` | `warning` | `warning--alt--filled` | `alert` | what needs care, such as a rate limit |
| `noticeSuccess` | `success` | `checkmark--filled` | `status` | what an action did |
| `noticeInfo` | `info` | `information--filled` | `status` | what's useful to know |

- **Roles:** screen readers announce an `alert` at once, and a `status` when they're idle.
- **Text:** the title and the message are sentences, with full stops. A notice goes above what it's about, such as the form whose errors it reports.
- **A note that a page always shows,** such as what changing a platform variable does to the projects (`platformVariableNotes()`), is a notice without a title: a warning when an action on the page has consequences elsewhere, and info otherwise. It's text on the page, never in a tooltip or behind a click.
- **A handler's notice,** such as a flash or a failure, is an `alert`, which `alertNotice(a)` shows. A failure ends with the ID of the API's request, in `font-mono`, which takes a line of its own where it doesn't fit after "Request ID:", and breaks only where a line is too narrow for it, as on a phone. A notice about a result that has a code, such as a registry's test, `auth_failed`, shows the code after the message, the same way, after "Code:", so that the user can look it up or report it.

### Tables

`.table` is Carbon's data table, at its 40px size: headers filled with `line`, in `text-heading-compact-01`, and rows divided by `line`. Cells are `muted`, and a row turns `fg`, filled with `hover`, under the pointer. [Lists](#lists) has the markup.

A table is wider than a narrow screen, so its panel scrolls (`overflow-x-auto`). The table is `relative`, so that its `sr-only` text, which is `absolute`, scrolls with it too: without a positioned ancestor inside the panel, that text would escape the panel's scrolling and widen the page.

### Content switcher

`.switch` is Carbon's content switcher: a 32px row of items in a 1px `fg` outline, rounded by 4px, whose selected item is inverted: `fg`, with `page` text. It's a `role="group"`, named by an `aria-label`, or by its label with `aria-labelledby`, and its items are of one of two kinds:

- **Buttons,** which change something on the page that they're on, with `aria-pressed` on the selected one, as the header's theme switch's ([Themes](#themes)).
- **Links,** each to the page of its choice, with `aria-current="page"` on the current one, as Create role's scope, whose form differs by scope, Add SSH key's source, which adds a field to paste a private key, and the status filter of the list of invites ([Lists](#lists)). A choice that changes what a form asks for is a link, so it needs no script, and its hint says that switching clears the form.

`linkSwitch(label, links)` renders a switch of links, named by `aria-label`, from its `switchLink`s. It's as wide as its items, whose padding narrows on a small screen, `px-2 sm:px-4`, so that five short ones, as the invites' statuses are, fit a 390px phone's, and it scrolls sideways on a screen too narrow for them.

`formSwitch(id, label, hint, links)` renders a form's switch of links, as Create role's scope and Add SSH key's source are: a field of the form, with a visible label, `<id>-label`, which names the group with `aria-labelledby`, and a hint, `<id>-hint`, under it, which `aria-describedby` ties to it. Its items fill the form's width.

### Diffs

`diffTable(hunks)` shows how two texts differ, line by line, such as a stack's revision and its latest: `lineDiff(a, b)`'s hunks, each with its lines, "Lines 4 to 12", in a `line` row, and 3 unchanged lines of context around its changes. Each line has its numbers, in the old text and the new, its marker, a minus sign for a removed line, on `danger` at 10%, and a plus for an added one, on `success` at 10%, and its text, in `font-mono`, wrapped where it's too long. The marker is `aria-hidden`: screen readers read "Removed:" or "Added:" before the text instead. The panel scrolls past 40rem. A sentence above it says which side is which: "Lines marked − are this revision's, and lines marked + the latest's."

### Copy button

`copyButton(target, what)` is a small ghost button, Copy with the `copy` icon, that copies the text of the element whose id is `target`, such as a key's public key, or, for a field, such as a playbook's content, its value as it is when the button is pressed, to the clipboard, without the spaces around it. Beside it, a `status` says "Copied.", or "Not copied. Select the text and copy it.", which screen readers announce, and clears itself after 4 seconds. Only screen readers read `what`: "Copy public key".

- **It's a web component,** `copy-button` ([Scripts](#scripts)), rendered `hidden`. The script shows it only where the browser lets a page write to the clipboard, which browsers do only in a secure context: over HTTPS, or from localhost. Elsewhere, there's no button that can't work, so the text that it copies stays easy to select: a `dd` of its own, in `font-mono text-code-02`, which breaks anywhere (`break-all`), as a public key needs.
- **A document,** such as a project's inventory, is copied as it is, with the line break at its end: `copyExactButton(target, what)`, whose element has the `exact` attribute.
- **A command to run** is a `pre` on a panel, in `font-mono text-code-01`, which scrolls sideways, with its copy button under it, as the Command line page's (`cliCommand`). It works as it's copied: nothing in it is left to fill in.
- **Copy what's long or exact,** such as a public key or a fingerprint, which the user pastes elsewhere, and never a secret, which no page shows.

### Documents

`document(label, html)` shows a Markdown document that the API made, such as a project's inventory, in an `article` named by `label`. `html` is what `renderMarkdown` returned, and nothing else: it goes into the page as it is.

- **Type:** `.document` styles what's in it. The document's headings start one level down, at `h2`, since the page has the `h1`: its title and its sections are `text-heading-03`, and theirs `text-heading-compact-01`. Text and lists are `text-body-01`, as wide as a page's text, `max-w-2xl`, and code is `font-mono text-code-02`.
- **Tables** are `.table`, each on a panel of its own that scrolls, so a wide one never widens the page. A cell stays on one line, but a sentence, from 40 characters on, wraps at its words, in a column of 256px at least. Code in a cell is as wide as its text up to 384px, which an ID fits, and then breaks anywhere.
- **What it doesn't render:** raw HTML, which is left out, and images, of which the description stays. A link goes to `http`, `https` or a place in the page itself, with `.link`; any other is its text.
- **Its page** has a switch of links above the document, Preview and Markdown, `?view=source`, then Download, a small ghost button's link, and Copy. The Markdown's view is a `pre` on a panel, in `font-mono text-code-01`, which scrolls sideways. The preview's page has the same `pre`, `hidden`, for the copy button. Above them, the page says when the document was generated, to the second, with Refresh, a link to the same view.
- **Text that people write,** such as a note's description (UI-41), is rendered by the docs' renderer instead, `docs.RenderText`, as a company's docs page is ([Docs pages](#docs-pages)), with the UI's icons and copy buttons in their places (`decorateDocs`): in `.doc`, with its notices, code blocks, tables and tabs, its headings one level down when it has `#` headings, their ids starting with a prefix, `md-`, so that they can't be the page's own, and neither raw HTML nor images, and links only to `http`, `https`, `mailto` and its own headings.

### Docs pages

The served docs (UI-36) have a layout of their own, `docsLayout`, which is Read the Docs's, drawn with this design system: no CSS, fonts or images of Read the Docs's. `/styleguide` shows a part of a page, and the dev lab with `MYLAB_DOCS_FIXTURES=1` every feature.

- **The frame:** the app's header (`appHeader`), which stays at the top of the window, with Sign in for a browser that isn't signed in, and no side navigation. The page's footer, not the frame's, has the licence and the source code's link (`docsFooter`). Below it, three columns, none of which is printed but the page, nor is the header.
- **The left column** (`.docs-sidebar`, `lg` and up): 288px of `surface`, with a `line` border at its right, which sticks below the header, as tall as the window below it (`--header-height`), and scrolls on its own. At its top, the docs' title, `text-heading-compact-01`, which links to the version's index, over the version, `text-label-01 muted`; the search field, a `.field`; then the navigation: each section's caption (`.docs-caption`), a label in capitals, and its pages' links (`.docs-link`), the side navigation's without icons, `text-body-compact-01`, indented one step, 16px, below the caption, and another for each level below (`docsIndent`), and the current page's `bg-hover`, `fg`, semibold, with the accent's bar, then its `##` headings, `muted`, one level in. At its bottom, after a line, the version switcher (`.docs-switcher`): a 40px `details`, "v: 0.3.1" with `chevron--sort`, whose list's links are indented 32px, as the project switcher's are.
- **The page:** in `main`, `max-w-3xl`, centered in what's left: breadcrumbs, `text-body-compact-01 muted`, with › between them and the page's own in `fg`, and View source, a `.link`, at their right; a notice for an earlier version's page; the title, `h1` in `text-heading-04`, with the description under it in `muted`; the content in `.doc`; Previous and Next (`.docs-pager`), panels with "← Previous" or "Next →" in `text-label-01 muted` over the page's title in `text-heading-compact-01 accent`, side by side from `sm`; and the footer, `text-label-01 muted`.
- **The content** (`.doc`): `h2` in `text-heading-03` with 32px above it, `h3` and below in `text-heading-compact-01` with 16px. Each heading has its link to itself, `#` in `muted` (`.doc-anchor`), which shows on hover and on focus. Links are the accent's, lists `disc` and `decimal`, inline code `font-mono text-code-02` on `surface`. A code block is on a panel that scrolls sideways, `text-code-01`, with the copy button below it. Tables are data tables on panels that scroll; notices are the design system's, with a semibold title and blocks in their body; images are never wider than the page.
- **Tabs** (`.doc-tabs`, the `doc-tabs` element): Carbon's line tabs, for the ways to do one task, such as the web UI's and labctl's. Each tab is a 40px button, `text-body-compact-01 muted`, as wide as its label plus 16px on each side, over a 2px `line`, which turns `line-strong`, and the label `fg`, under the pointer; the selected tab is `fg` and `text-heading-compact-01`, over the `accent`, which the text contrast table checks on `page`. The list scrolls sideways when it's wider than the page, and the panel below it has the content's spacing. The API renders the list `hidden`, and each panel with its label, `text-heading-compact-01`, above its content: without the script, every panel shows, one after the other ([Scripts](#scripts)). The script shows the list, hides the labels and the panels that aren't selected, and follows WAI-ARIA's tabs pattern: the list is a `tablist`, named by the heading above it, each tab a `tab` with `aria-selected` and `aria-controls`, each panel a `tabpanel`, focusable, which its tab names; Left and Right move to the tab before or after, wrapping, Home and End to the first and the last, each selected as it gets the focus, and Tab moves from the selected tab to its panel. Choosing a tab chooses the tab with its id in every group of the page, without moving the chosen tab on the screen, and the browser remembers it for the pages that it opens next: the ids chosen last, 20 at most, in `localStorage`, of which a group selects the first that it has, else its first tab. A page prints the panels that are selected, or all of them without the script.
- **Highlighting:** chroma's tokens, as classes of their kind, in the tokens' colors, so both themes work: `hl-keyword` and `hl-heading` `accent`, `hl-string` and `hl-inserted` `success`, `hl-number` and `hl-attribute` `warning`, `hl-function` and `hl-builtin` `info`, `hl-tag`, `hl-variable` and `hl-deleted` `danger`, `hl-comment` `muted` and italic, and `hl-prompt` `muted`, which a selection leaves out.
- **On this page** (`.docs-toc`, `xl` and up): 224px at the right, which sticks below the header, as tall as the window below it at most, and scrolls on its own, with its caption over its `##` and `###` headings, `.link`, the `###` indented 16px. A heading that it, or an address's `#`, leads to shows below the header (`scroll-padding-top`), 16px under it.
- **Narrow screens:** below `lg`, the left column is in Menu, and below `xl`, "On this page" is above the content: each a `.docs-menu`, a panel whose 48px summary has `chevron--down`, which turns up once it's open. Neither needs a script. At 360px, nothing scrolls sideways but a code block or a table, in its panel.
- **Search:** the page's field, with Search, keeps the words; each result is a `.link` to its section, "Page › Heading", over its snippet in `muted`, whose matches are `mark`, on the warning's tint (`.docs-snippet`).
- **The company docs** (UI-42) are a docs page too, for signed-in users: the left column starts with a switch of links (`linkSwitch`), mylab and Company, in mylab's docs as well, and has the docs' title over their folder and commit, `font-mono text-code-01 muted`, in place of the version, and no version switcher. Their navigation is their folders: a folder with a page is a `.docs-link`, whose folders show while it, or a page below it, is read; one without a page is a `.docs-folder`, a `details` whose summary is a link's, `text-body-compact-01 muted`, with `chevron--down` at its right, which points right while it's closed, and open while a page below it is read. Their top level starts at the column's 16px, since it has no captions, and each level below is one step in, 16px, then 8px from the sixth on, until half of the column is left. Under a page's title, a line of `text-body-compact-01 muted` says when it changed, a relative time, in which commit, `font-mono`, and View on the forge, a `.link`; its problems are a warning notice, then a list of each one's place, `font-mono`, and message. A project's docs are in the project's pages, in `layoutWith`: the page takes `main`'s width, under Menu, which has their navigation and search at every width, and "On this page" is a `.docs-toc` at the right of `main` from `xl` up, and folded above the content below, as the platform's. No panel of their navigation is beside the page. `/styleguide` shows the left column.
- **Ids:** the page's own elements' ids have a colon, `docs:search-side`, as the code blocks' have, `code:1`, and the tabs' panels', `tab:1:ui`, with their tabs' `tab:1:ui:tab`: a heading's id, as GitHub makes it, never has one, so they can't clash.

### Code editor

`codeEditor(kind, document, problems)` makes a field's textarea, its children, a code editor: CodeMirror 6, bundled into `vendor/codemirror.js` ([Credits](#credits-and-licenses)), with YAML's syntax, line numbers, search (Ctrl-F, or Cmd-F), and Tab, which indents with spaces, 2 to a level. Escape, then Tab, leaves the editor, as CodeMirror's accessibility guidance has it, since Tab no longer moves the focus. The forms of the projects' playbooks and of the platform's have one.

- **The textarea stays:** the page renders the field as any other, and the script hides the textarea, puts the editor after it, and writes the editor's text back to it a moment after each change, and when the form posts. Without the script, the textarea works as it is, and the form posts the same. The textarea's label focuses the editor, which screen readers read with the textarea's label, hint or error, and whether it's invalid. A `readonly` textarea gets a read-only editor, which still selects, copies and searches.
- **Kinds:** `kind` names the document's kind, such as `playbook`, which has its own schema: the keys that the editor completes, as the user types a key, or at Ctrl-Space. A playbook's are a play's, on a line indented by 2 at most, and a task's, below, without what the master refuses, such as `vars_files` or `local_action`. Each editor has its own document, named by a URI of its kind, `mylab:playbook/<document>.yaml` (`data-uri`), where `document` is the playbook's ID, or `new`; no kind shares another's schema. A kind that `code-editor.js` doesn't know gets YAML without completions. `compose`, a stack's Compose file (UI-21), has the keys of the top level, at no indentation; none at 2, where the names of services, networks, volumes, configs and secrets go; a service's, a config's, a secret's, a network's or a volume's at 4; and deeper, those of deploy, healthcheck, ports, volumes, logging, and a service's configs and secrets; never what the master refuses, such as `build`, `env_file` or `file`.
- **Markers:** `problems` names, by its id, the element that lists the problems that the page shows about the document, such as a playbook's errors and warnings, or is `""` for none. Each problem is a link to the field, `<a href="#content" data-line data-column data-severity data-message>`, which the editor shows as a lint marker, underlined, with a dot in the gutter and its message under the pointer, at its line and column, which count characters from 1, a tab as one, as the API's do. Clicking the link moves the editor's cursor there, and focuses it; without the script, it leads to the field.
- **Colors** are the tokens: `fg` on `field`, with a `line-strong` bottom border and an `accent` focus outline, as a field; `surface` gutters with `muted` numbers; `hover` for the current line; `line` for the selection. The syntax: keys `accent`, strings `success`, numbers and booleans `warning`, tags, anchors and directives `info`, comments and punctuation `muted`, all of which the text contrast table checks on `field` and `hover`. Errors are `danger` and warnings `warning`. The values follow the page's theme, as the tokens do.
- **The Content-Security-Policy** holds: the bundle has no `eval` and starts no worker, which `TestScripts` checks, and CodeMirror adds its styles as inline styles, which the policy allows. Its base themes draw the lint markers as `data:` URL images, which the policy refuses, so the editor's theme draws them with CSS instead.

### Vitals

A host's vitals, which its worker reports (DESIGN §13), show in one set of components: a worker's page has them, with the host's network interfaces, and the Cluster page's node cards and the project overview's server cards have their bars and interfaces, fed by the overview stream's snapshots rather than polls. A card's bars are CPU, memory, and the panel's bar for each filesystem, with its device and type, and Other storage for one that failed (`filesystemBars`, #216): never one Storage bar of a single filesystem. The styleguide shows each of their states.

- **`vitalsPanel(v)`** is a panel of a host's vitals: when the master got the report, as a relative time ([Timestamps](#timestamps)), with the warning status Stale once it's older than two intervals; the CPU's use in words, "CPU 37 %", with its load averages, over 1, 5 and 15 minutes, and its cores beside it, over the CPU chart; the memory bar, and swap's, thinner, below it, only when the host has swap; a bar for each filesystem, the root's, Docker's data root's, and each disk's under `/mnt`, `/media` or `/srv` (#204), with its device and type in `helper` text under it, "/dev/sdb · ext4", and "Docker's data root" on the one that holds it; the stacks' missing volumes, when there are any, as Missing volumes with the failed status Missing, each volume's name and directory in `font-mono`; and the host's uptime, its network's traffic, in and out per second, and its running and total containers. On a wide screen, the CPU and the bars sit side by side. A panel with a `poll` path is a [live page](#live-pages)'s: htmx gets it again from there, alone, every interval, and swaps it in place.
- **`usageBar(u)`** is a usage bar: its label, and its text, "3.1 GiB of 8 GiB (39 %)", or a filesystem's path (`path`), in `font-mono`, and "16 GiB of 64 GiB (48 GiB free)", always visible, over an 8px bar, 4px for swap. The bar is a `role="progressbar"` with `aria-valuenow`, from 0 to 100, `aria-valuemin`, `aria-valuemax`, and `aria-valuetext`, which says its text, and its label names it. It's an SVG, a `line` track with a fill as long as the percent, so it needs no inline style. The fill is `accent` below 80 %, `warning` from 80 % and `danger` from 90 %, and a status says so in words beside the text, High (`statusWarning`) or Critical (`statusFailed`), so the level doesn't rest on color alone. A filesystem's percent is of what's used and free, as `df`'s, since its total has a reserve that's neither.
- **Units:** bytes are binary, as the kernel counts them: `B`, `KiB`, `MiB`, `GiB`, `TiB`, with a decimal below 10 of a unit, "3.1 GiB", unless it's whole, "8 GiB". Percents are whole, with a space: "39 %". Periods have their two largest units, "3 days, 4 hours".
- **Unavailable:** a field whose collector failed is null, and shows the warning status Unavailable, with the collector's message from the report's `errors` under it, in `helper` text, never an empty bar or a 0. A filesystem that failed while another didn't shows as Other storage. While the worker has no report, as when it isn't connected, the panel says Unavailable, and why, and shows only the CPU chart, whose line breaks.
- **The CPU chart,** `cpuChart(id, interval)`, is the `cpu-chart` web component ([Scripts](#scripts)): the CPU's use over the last five minutes, a 2px `accent` line over its area at 15%, on a `field` with `line` grid lines at 25, 50 and 75 %, a fixed 0 to 100 % axis, and its labels. Its points live in the browser only, so it starts empty when the page opens, and each swap of the panel gives it the report's point, from a `cpu-point` element, which it plots once, by the report's `collected_at`. A gap breaks the line, which never drops to 0: a worker that's unavailable, a CPU collector that failed, or a wait of over 2.5 intervals between two points. It's `aria-hidden`, since the panel says the CPU's use in words, and htmx keeps it across swaps (`hx-preserve`), with its points.

### Log viewer

A service's logs show in a log viewer, the `log-viewer` web component ([Scripts](#scripts)) around a list of lines, which follows the logs' stream ([Live pages](#live-pages)): htmx appends each batch of lines to the list (`hx-swap="beforeend"`).

- **A line** is one row of text, `font-mono text-code-02`, which wraps anywhere, as `docker logs -t` shows it: its time, in UTC, to the second, `2026-12-08T16:54:49Z`; its stream, `out`, `err`, in `warning`, or `tty`; its task's short ID, in `muted`; and its text. The text is only text: the UI drops the terminal's escape sequences, such as colors, and the other control characters but tabs, and templ escapes the rest, so a line with `<script>` shows it.
- **The list** is a panel 32rem tall, which scrolls, `role="log"`, named "Log lines", which takes the focus, so that the keyboard scrolls it, and which screen readers don't announce line by line (`aria-live="off"`).
- **The script** keeps the latest 10,000 lines (`max-lines`), dropping the oldest. While the list is scrolled to its end, it follows the end; once the user scrolls up, it stays put. Pause holds the new lines aside, up to 10,000, and its button turns to Resume, which appends them; Scroll to end goes back to the end. A count says how many lines the list has, and how many are held, and a status, which screen readers announce, says Paused or Resumed. The buttons are rendered hidden, and the script shows them: without it, the lines still append.
- **The end** of the stream, or why it couldn't start, shows as a notice below the list, and the stream closes: every line shown, the logs ended, 4 hours reached, or what failed, such as a cluster that's unavailable.
- **A command's output on the servers** (DESIGN §13) shows in the same viewer, which the `server-command` script fills: each line is its server's name, semibold, in the server's color, `accent`, `info` and `success` in turn, by its place in the command, then `err`, in `warning`, for stderr's, then the line. Each server's name in the results above the list has its color too, so that the colors read as a key; the names carry the meaning, not the colors. Show, a select above the list, shows one server's lines, and hides the others, which it keeps.

### Terminal

A container session shows in a terminal, the `container-terminal` web component ([Scripts](#scripts)): xterm.js, with its fit addon ([Credits](#credits-and-licenses)), on a panel 60 % of the window's height, 256px at least, and as wide as the content, whose columns and rows follow the window's size.

- **The session** opens as the page loads: the element's `socket` is the UI's WebSocket route, which relays the API's (DESIGN §13), and its `command`, a JSON array of strings, is what the session runs, as a TTY of the terminal's size; each change of the size sends a resize. Leaving the page ends the session, and a page that the browser restores from its back-forward cache says that the connection closed.
- **The status**, a `helper` line that screen readers announce (`role="status"`), says where the session is, with the element's `data-connecting`, `data-open`, `data-ended` and `data-lost` texts: connecting, connected, with how to move out of the terminal, ended, or that the connection closed before the session's end. Its rendered text says that the terminal needs its script, which replaces it.
- **The end** shows the UI's notice of why the session ended above the terminal ([Notices](#notices)): an info notice for a process that exited, with its exit code, a warning for one ended from the list of sessions, and an error for one that failed or didn't open, with its code. The terminal writes the same, dim, after the output, and takes no more input, and Reconnect shows: a small secondary button, a link to the page, which opens a new session.
- **Keys:** the terminal takes every key, as a terminal must, Tab and Escape too, so Tab alone can't leave it. Tab right after Escape isn't sent: the browser moves the focus on, as with the code editor's Escape, then Tab. The status says so.
- **Colors** are the tokens: `fg` on `field`, as the code editor, with an `fg` cursor and a `line` selection; the terminal's red, green, yellow, blue and cyan, and their bright ones, are `danger`, `success`, `warning`, `accent` and `info`. The others are xterm.js's own. Its minimum contrast ratio, 4.5:1, darkens or lightens any color that a program draws, a token's too, that has less contrast on the background, so `ls --color` reads in both themes. The script reads the tokens' values in the page's theme, and again when the system's theme changes. The font is IBM Plex Mono at 14px, which loads before the terminal measures its cells.
- **The Content-Security-Policy** holds: xterm.js has no `eval` and starts no worker, which `TestScripts` checks; it styles its rows through the DOM and a style element, which the policy allows; and its stylesheet, `vendor/xterm.css`, is the master's, which the page links. The WebSocket is the master's too, which `default-src 'self'` covers.

### Drawer

A drawer shows one item of a list over the list, as a service's does over the cluster's services, and a Kubernetes pod's or workload's over the namespaces (DESIGN §13), without leaving it: the list's page, at the item's own path, such as `/projects/{id}/services/{service_id}`, with the drawer open, so it's a link, and works without a script.

- **It's an `aside`,** named by its heading (`aria-labelledby`), fixed to the right, 576px wide (`sm:w-xl`), below the header, on `surface`, with a `line` left border, and the whole screen on a phone. It comes first in the page's content, before the list, so the keyboard and screen readers reach it first. Its margin is 0 (`my-0`), since the page's `space-y-12` would shorten it.
- **The content makes room for it** on a wide page, the Cluster page (UI-57): from `2xl`, 1536px, where the content still has 640px beside the side navigation's 256px and the drawer's 576px, `main` gets a right margin of the drawer's width (`2xl:mr-144`, 36rem, as `sm:w-xl`), so nothing of the page sits under the drawer. The page sets it with its frame's `drawer` (`page.mainClass()`), so it holds through the live region's swaps, which replace what's inside `main`, and opening another drawer, a page of its own, keeps it; closing gives the width back. Below `2xl`, and on a phone, where the drawer is the whole screen, the drawer covers the page as before: there's no room for both.
- **Its heading** is the item's name, under a label of its kind, Service, with a ghost link that closes it, the `close` icon, which only screen readers read: "Close the service's drawer". Closing goes back to the list, with its filters.
- **A form in a drawer,** as New job's, over the list of jobs, and Edit job's, over the job's page (UI-52), is the form of a page of its own, without its panel: the drawer is its panel. Its drawer doesn't refresh. A post that fails renders the page under it and the drawer again, with the errors at their fields; one that works goes to the item's page (303), and Cancel, a link, closes the drawer as its close link does.
- **It refreshes** as a [polled region](#live-pages), below its heading, every 2 seconds, which the API's 2 seconds of sharing make the fastest worth asking. While the cluster can't answer, the region shows why, and keeps polling, so it shows the item again once it can. An item that's gone closes the drawer: the poll's answer sends htmx to the list (`HX-Redirect`), with a flash that says so, as a `GET` of the drawer does.

### Dialog

A dialog asks before something that's hard to undo, where a page of its own would lose what the form holds, such as a command as root on more than one server, which the server commands' form asks about (DESIGN §13). It's a `<dialog class="dialog">`, which the page's script opens with `showModal()`: a panel, `surface` with a `line` border, 448px wide at most and 16px in from a phone's edges, in the middle of the window, over the page, which `page` at 80% dims behind it. The browser keeps the focus inside it, and Escape closes it.

- **Its heading,** `text-heading-03`, asks the question, and names it (`aria-labelledby`). Below it, what the action affects, such as the servers' names and the command, as text that the script sets, never HTML; then a button set: Cancel, then the action's primary button, named for what it does, "Run as root".
- **Its form** is `method="dialog"`: each button's `value` becomes the dialog's `returnValue` as it closes, which the script reads; Escape leaves it empty, as Cancel does. Cancel has the focus first (`autofocus`), so that Enter alone doesn't act, and the focus goes back to the button that opened it.
- **Without the script,** nothing opens it: the page that has one needs its script anyway, and says so.

`/styleguide` shows one in place.

## Patterns

### Pages

Every page but the docs' ([Docs pages](#docs-pages)) renders in `layout`, which gives it its frame, Carbon's UI shell:

- **The header** (`.shell-header`): full width, 48px, `surface`, with a `line` border below it, which stays at the top of the window while the page scrolls (UI-45), above the content and below the drawers, and isn't printed. At its left is the product's name, which links home, to the list of projects, `/`. At its right are the theme switch and, for a signed-in user, their display name with the `user--avatar` icon, which links to their account, `/account`, then Sign out, a form's button. A browser that isn't signed in gets Docs there, which links to `/docs`, and on the docs' pages Sign in, which comes back to the page; its name links home only on the docs' pages, since home is sign-in. The name (`.shell-name`) and the actions (`.shell-action`) are 48px tall; the actions are `muted`, and turn `fg` on `hover` under the pointer. From `sm` up, it's one row: below `md`, the user's name is at most 128px wide, and from `md` up 256px, an ellipsis cutting it short. Below `sm`, 640px, it's two rows, the name and the theme switch over the user and Sign out, at its right, and the user is only the icon, as Carbon's header actions are, and only screen readers read their name. `--header-height` is its height, with its border, 49px or 97px: what sticks below the header starts there, and a heading that an anchor leads to shows below it (`scroll-padding-top`).
- **The footer** (`sourceFooter`), at the bottom of every page but the docs': `text-label-01 muted`, `px-8 py-4`, with **AGPL-3.0**, a `.link` to the docs' Licences page, and **Source code**, a `.link` to the master's source, which AGPL-3.0 asks a master to offer its users (REL-09). It's `Config.SourceURL`, which the master sets from `MYLAB_SOURCE_URL` or its build. The docs' footer has the same links after the version (`sourceLinks`).
- **The side navigation** (`sideNav`), for a signed-in user only: a `nav` named Main, under the header, 256px of `surface` with a `line` border at its right, as tall as the page. Its links (`.sidenav-items`) stick below the header while the page scrolls, as tall as the window below it at most, and scroll on their own when they don't fit. It isn't printed. Its links are in sections, divided by a line, each under its title, if it has one. A link (`.sidenav-link`) is 32px, semibold and `muted`, with its 16px icon 24px before the label, and turns `fg` on `hover` under the pointer. The current page's link has `aria-current="page"`: `fg` on `hover`, with a 3px `accent` bar at its left. Below `md`, 768px, the side navigation stacks above the content, full width, and scrolls with it. The platform's has three sections (UI-45): Operations, Administration and Documentation.
- **The project switcher** heads the side navigation of a project's pages: a `details`, whose 48px summary (`.sidenav-switcher`) shows "Project" over the project's name, which an ellipsis cuts short, with the `chevron--sort` icon at its right, and `hover` under the pointer. It opens on the viewer's other projects, in the list's order, then All projects, which leads to the list, home; its links are the side navigation's, indented 32px, and a long name wraps. It lists them on each page of a project, from `GET /projects`. Should that fail, it has only All projects, and the page still renders.
- **The content,** in `main`: the page's flash, if it has one ([Flashes](#flashes)); the page's title, an `h1` in `text-heading-04`, with a line of `muted` text under it if the page needs one; then its sections, each with an `h2` in `text-heading-03`. `main` is 896px at most (`max-w-4xl`). **A wide page,** whose tables need the window's width, as the Cluster page's do (UI-57), sets its frame's `wide`, and `main` takes the full width: its text and its panels of facts keep their reading width themselves (`max-w-2xl`), and a grid of cards, such as the nodes', takes its columns from its own width (`@container`, `@md:grid-cols-2 @5xl:grid-cols-3 @7xl:grid-cols-4`), so that it has fewer while a drawer takes room. Only the Cluster page is wide.
- **A page's main action,** such as Create project on the list of projects, is a primary button at the right of the title and its text, which wraps below them where they don't fit beside it: the title and the text are in a `grow basis-96` box, beside the button, in a `flex flex-wrap items-start justify-between gap-4` row.
- **The title** in the browser's tab is the page's title, then, on a project's page, the project's name, then "· mylab": "Settings · genomics · mylab".

A page is a handler, which renders a templ component in the layout. Its handler takes the viewer, `v`, the signed-in user, and `Handler` wraps it in one of four:

- **`s.signedIn(h)`,** for a signed-in user's pages: it asks the API who the session's user is, and what they may do on the platform, then calls `h`. A browser that isn't signed in goes to `/sign-in?next=` the page, and comes back once it's signed in.
- **`s.aboutDevice(h)`,** for the pages of device logins: as `signedIn`, and the browser also remembers the login's page in a cookie, for a sign-in with an emailed link, whose page has no `next`. Its posts come back to the login too.
- **`s.inProject(h)`,** for a project's pages, whose path has its ID, `/projects/{id}/…`: as `signedIn`, and it asks the API what the user may do in the project too, `v.perms.Project`, and for the project, which it passes to `h` and the frame shows. A project that doesn't exist, or that the viewer doesn't see, is the 404 page, as the API answers both.
- **`s.anyone(h)`,** for the pages that anyone may see, such as the 404 page: `v` is nil for a browser that isn't signed in, which gets no side navigation.

`s.newPage(r, v, title)` builds the frame, and `s.render` renders the page into a buffer first, so that a template that fails answers a plain 500 rather than half a page. For example, a page of invites would be:

```go
func (s *server) invites(w http.ResponseWriter, r *http.Request, v *viewer) {
	invites, err := v.api.invites()
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	s.render(w, r, http.StatusOK, invitesPage(s.newPage(r, v, "Invites"), invites))
}
```

```templ
templ invitesPage(p page, invites []invite) {
	@layout(p) {
		<div class="space-y-4">
			<h1 class="text-heading-04">Invites</h1>
			<p class="max-w-2xl text-muted">People you invite get an email with a link to join.</p>
		</div>
		<section class="space-y-4">
			<h2 class="text-heading-03">Pending</h2>
			…
		</section>
	}
}
```

- **Code goes in `.go` files,** templates only lay it out: golangci-lint skips the Go that templ generates, so code in a template isn't linted.
- **The side navigation** is the platform's, `platformNav(perms)`, with Projects and Command line for everyone, on the pages that aren't in a project, and the project's, `projectNav(proj, perms)`, under the project switcher, on a project's pages. A page with a link in it adds the link there, in its section, and a link that the viewer's permissions rule out isn't there, as Settings isn't for a viewer. Nor is a section that's left without links (`withSections`): the platform's Administration section, with the pages that set the platform up, such as Roles and the platform's Variables and Playbooks, is there only for a viewer who may see one of them. A project's side navigation has Overview, Alerts, Inventory and Docs, the project's company docs (UI-42), then its sections, in this order: **Provisioning**, the resources that runs and deploys use (SSH keys, servers and the commands on them, registries, variables, playbooks, their runs and their jobs (UI-52), and the workers and their join tokens); **Deployments**, the stacks in a Swarm project, or the namespaces and resources in a Kubernetes project, never both; **Monitoring**, the Cluster page, whose services' drawers Cluster leads to as well (`below`), and the container sessions; and **Administration**, the project's members, its services' webhooks, its audit log and settings. `s.nav` adds the Development section, and marks the current link: the one whose path is the longest that the page's path is, or is below. So Settings is current on `/projects/{id}/settings/delete`, and Overview, at `/projects/{id}`, on the project's other pages. `/` covers only itself, so a link there that leads to more pages names their path as its `below`, as Projects does with `/projects`.
- **A new route** goes in `Handler`, in `web.go`, and a page that only development has goes under `cfg.Development`, as `/styleguide` does.

### Calling the API

The UI is a client of the API (DESIGN §13). `v.api` calls it in process, with the session's token, and `s.api(r, "")` without one, for a browser that isn't signed in. Each operation that the UI calls is a method of `apiClient`, in the `.go` file of the pages that use it, which decodes the API's answer, or returns its problem as an `*apiError`.

- **A list** comes in pages. `listAll[T](c, path)` reads every page, 200 items at a time, each after the last page's `next_cursor`, and returns the items in the API's order. A list of more than 50 pages is an error, rather than a page that shows it cut short.
- **A page whose call fails** answers with `s.failPage(w, r, v, err)`. A 401, whose session has ended, sends the browser to sign in again, with the flash "Your session has ended." Any other error renders the error page, with the API's status, what failed, and the request's ID, which the master's log has.
- **A form whose post fails** renders the form again, with a notice above it. `validationErrors(err)` returns the errors of a 422 `validation_failed` by field, `setFieldErrors` puts each under its field, as "Email isn't an email address, such as ann@example.com.", and `fixBelow(n)` is the notice's message. `s.failure(r, err)` is the notice of any other error, such as a 429's "Too many attempts. Try again in 42 seconds.", with its status, and `passRetryAfter` passes a 429's `Retry-After` on. `s.formFailed(w, r, err, title, fields…)` does all of that, and returns the notice, titled title, such as "Profile not saved.", and the status.
- **What the API refuses is what the page says.** A page doesn't check permissions before it calls the API; it shows what the API answers. Pages hide only what the viewer's permissions plainly rule out, such as a button that would get a 403.
- **A form that the viewer may not use,** by their permissions, such as Create project without `projects.create`, answers `s.notAllowed(w, r, v, message)`: the 403 page, "Not allowed", whose message says which permission the form takes, rather than a form whose post would fail. A post that the API refuses with a 403 or a 404, which no change to the form would fix, renders the error page too: `refused(err)` tells.

### Flashes

A post that works answers 303, and the page that it redirects to says what it did, with a flash: `s.setFlash(w, alert{kind: noticeSuccess, title: "Invite sent."})`. The layout shows it above the page's content, and `s.render` deletes its cookie, so it shows once. Its cookie is signed, so no other site can make a page show a notice, and it lasts a minute.

### Scripts

A page that needs a script gets a web component: a custom element, which a static `.js` file in `internal/web/static/` defines, and the page loads with `<script type="module" src={ staticPath(…) }>`. The Content-Security-Policy refuses inline scripts and `eval`. The element works on the markup that the server rendered.

| Element | File | What it does | Where |
| --- | --- | --- | --- |
| `fragment-token` | `fragment-token.js` | posts the token of the link that opened the page, `#token=…`, after it removes the token from the address bar and the history; also when the link is pasted into the page it opens, which changes only the fragment, so the page doesn't load again | `/sign-in`, `/accept-invite` |
| `copy-button` | `copy-button.js` | copies the text of the element that its `for` names to the clipboard, and says whether it did; it shows itself only where the browser allows that | an SSH key's page, a server's, a job's ID (UI-52), a new join token, Install workers' checksums and commands, the hosts' addresses on the Cluster page, a project's overview and a worker's page, a Kubernetes namespace's Services' cluster IPs and DNS names and its pods' IPs, and a pod's IPs in its drawer (UI-54), and a git repository's page: its deploy key, its webhook's URL, its new secret and a new host key (UI-42), and a note's description's code, on its page and in the editor's preview (UI-41) |
| `busy-form` | `busy-form.js` | lets the form inside it post once, however often it's submitted, and has the button that posted it say what's under way until the next page loads | the forms of a project's servers and registries, those that start a run, a job's Run now (UI-52) among them, deploy a stack or a resource, restore a revision or remove a stack or a resource from the cluster, those that create or delete a namespace, and Sync now and Accept new host key of the GitOps pages (UI-42) |
| `relative-time` | `relative-time.js` | shows the time of the `time` inside it relative to now, and keeps it up to date | relative times ([Timestamps](#timestamps)), on live pages, the styleguide, the GitOps pages, the company docs' pages (UI-42) and the jobs' pages (UI-52) |
| `code-editor` | `code-editor.js`, which imports `vendor/codemirror.js` | makes the textarea inside it a code editor, CodeMirror 6, which writes its text back to the textarea, and shows the problems that the page lists as lint markers | a playbook's content |
| `keep-open` | `keep-open.js` | keeps which `details[data-key]` inside it the user opened or closed across the swaps of a live region that replaces it, by its `name` and the keys, as long as the page lives; with `store`, a key of `localStorage`, the browser remembers the ones left open for the next visits, which is for disclosures that start closed. It opens the one whose `id` the page's address names, once, without remembering it | the Cluster page's stacks, a Kubernetes project's namespaces, and the steps of a CI run's jobs |
| `cpu-chart`, `cpu-point` | `cpu-chart.js` | draws the CPU's use over the last five minutes, in its SVG, from the points that each `cpu-point`, which names it, gives it; it moves along each second, and keeps its points while htmx swaps the panel around it | the CPU chart of the vitals ([Vitals](#vitals)) |
| `log-viewer` | `log-viewer.js` | keeps the latest `max-lines` of the lines that htmx, or another script, appends to its list, follows the list's end while it's scrolled there, and has Pause, which holds the new lines aside, Resume and Scroll to end | a service's logs, a pod's and a workload's ([Log viewer](#log-viewer)), and a command's output on the servers |
| `doc-tabs` | `doc-tabs.js` | shows one tab of a group at a time, with WAI-ARIA's keys, chooses the same tab in the page's other groups, and remembers the choice in `localStorage`; without it, every tab's panel shows under its label | a docs page's tabs ([Docs pages](#docs-pages)), and a note's description's (UI-41) |
| `container-terminal` | `container-terminal.js`, which imports `vendor/xterm.js` and `vendor/xterm-addon-fit.js` | opens a container session over the WebSocket at its `socket`, with the command of its `command`, in a terminal, xterm.js, that fills its screen; sends what's typed and each resize, writes the output, and shows the session's end, and Reconnect | a terminal in a container ([Terminal](#terminal)) |
| `server-command` | `server-command.js` | posts the form inside it with `fetch`, accepting a stream, which the UI's route relays from the API's command, and puts each event's fragment in its place: the servers and their results, each line of output in a `log-viewer`'s list, each server's result, the end, or the API's refusal; asks in its [dialog](#dialog) before a command as root on more than one server, and before leaving the page while one runs; Stop ends the stream, then it gets the command's record until each server's end shows; All checks every server, and a select shows one server's lines | the server commands' form (DESIGN §13) |
| `local-time` | `local-time.js` | fills each `time[data-local-time]` inside it with its time in the browser's time zone, each `[data-local-zone]` with the zone's name, and shows each `[data-local]`, which the page renders hidden; where the browser's clock shows what the job's time zone's or UTC's does, it shows nothing more | a schedule's times ([Timestamps](#timestamps)): a job's form's and its page's next times (UI-52), and the styleguide's |
| `live-status` | `live-status.js` | says "Reconnecting…" while the live region around it reconnects after its stream dropped, from htmx's `htmx:sseError` and `htmx:sseOpen`, and nothing once it's back; without it, the region reconnects all the same, without saying so | the Alerts page's table (UI-40) |

- **`fragmentToken(action, next, pending)`** renders the element: a hidden form, which the script fills in with the token and posts to `action`, and an info notice, `pending`, which shows while the post is on its way. Without a token in the fragment, the element stays hidden and does nothing.
- **Tokens stay in the fragment.** Browsers send a URL's fragment neither to a server nor in a `Referer`, so links that carry a token carry it there (DESIGN §6.3), and only a post's body takes it to the server.
- **`copyButton(target, what)`** renders a `copy-button` ([Copy button](#copy-button)), with its script's `<script>` element. A page with several loads the script once: browsers run a module once, however many elements load it. `copyButtonElement(target, what)` is the element alone, for a fragment that a live region swaps in, which may hold no script: the page loads the script outside the region.
- **`vitalsPanel(v)`** renders the vitals ([Vitals](#vitals)), with `cpu-chart.js`'s `<script>` element before the panel. A poll answers `vitalsRegion(v)`, the panel alone, since htmx swaps the panel's outer HTML: the script stays, once, rather than come again with each poll.
- **`codeEditor(kind, document, problems)`** renders a `code-editor`, with its script's `<script>` element, around its children: a field whose textarea holds a document, such as `textArea(f.content)` ([Code editor](#code-editor)).
- **`busyForm()`** renders a `busy-form`, with its script's `<script>` element, around its children: a form whose post takes a while, such as one that probes a server over SSH, which a second press of its button, or of Enter, would post again. Its submit buttons say what's under way in `data-busy`, `<button type="submit" class="btn btn-primary" data-busy="Probing…">Probe server</button>`, which the one that posted the form shows, aria-disabled, until the next page loads ([Buttons](#buttons)). A submission that another script stopped doesn't count, and one that the browser's validation refuses never happens. A page that the browser restores from its back-forward cache, as when the user goes back to it, can post the form again. Without the script, the form posts as it would without the element.

### Live pages

A live page updates from the API's streams of server-sent events (DESIGN §13), which the UI proxies: the page's stream is one of the UI's routes, which calls the API's stream in process, with the session's token, and sends the browser HTML fragments, which templ renders, so the browser never holds a token. htmx and its SSE extension swap them in.

- **A live page** sets `page.live`, and its layout's head loads htmx and its SSE extension, with the `htmx-config` meta element (`htmxConfig`): `allowEval` off, so no `hx-on` and no expressions, which the Content-Security-Policy would refuse anyway; requests to the master only (`selfRequestsOnly`); no script in what it swaps in; no styles of its own; and no history, so nothing of the page goes into the browser's storage. Other pages load neither.
- **A live region,** `liveRegion(stream, state, target)`, connects to `stream`, one of the UI's routes, which serves it with `serveLive` and a `liveFeed`: the API's stream, and how each of its events becomes the page's, its name and its fragment, rendered by templ, so whatever the event holds is escaped. The region's children are its content: each element with `sse-swap="<name>"` swaps in the events of that name, as its `hx-swap` says, such as `afterbegin` for a list, newest first, which `aria-live="polite"` announces. The page's events have the API's IDs, so the browser's `Last-Event-ID`, when it reconnects, resumes the API's stream after the last event that it got.
- **A reset** (`reset`), when the stream missed events, because the browser read too slowly or the stream couldn't resume, such as after the master restarted, makes the region get `state`, which answers the element with the id `target` again, fresh, and replaces it. A feed of the project's events, which the API doesn't replay from before the stream started, such as a run's status, sets `fresh`: the stream that the browser opens, rather than resumes, starts with a reset, so that a change between the page's render and the stream's start isn't missed.
- **A stream that ends for good** (`ended`), because its session ended, or the user may no longer see it, closes, and the region gets `/live/reload`, which tells htmx to load the page again (`HX-Refresh`): an ended session then sends the browser to sign in, as a 401 does, and a page that the user may no longer see shows why. A stream that ends for a shutdown reconnects and resumes once the master is back. A request of htmx's whose session has ended gets `HX-Redirect` to sign in, so that htmx doesn't swap the sign-in page in.
- **A polled region** is for what the API keeps without a stream, such as a worker's vitals, which only its latest report has, or a service's drawer, which the cluster answers live: the region gets itself again, alone, from one of the UI's routes, `hx-get` with `hx-trigger="every <interval>"` and `hx-swap="outerHTML"`. A poll that fails swaps nothing, and the next tries again. What the region keeps between polls, such as the CPU chart's points, is an element with an id and `hx-preserve`.
- **A region that a snapshot replaces whole,** such as the Cluster page's, swaps the event's fragment into its content (`sse-swap`). A disclosure in it that the user may open or close keeps their choice across the snapshots in a `keep-open` ([Scripts](#scripts)), by its `data-key`. An element in it that keeps state in the browser, such as a CPU chart's points, keeps its id from one snapshot to the next, with `hx-preserve`, so htmx keeps the element; its script is on the page, outside the region, once.
- **A region that follows a form's fields,** as a job's form's next times (UI-52): a page whose form has one sets `page.live`, for htmx. The region gets its content again from one of the UI's routes, `hx-get`, with the fields' values (`hx-include`), a moment after they change as they're typed, `hx-trigger="input changed delay:500ms from:#schedule, …"`, and swaps it in (`hx-swap="innerHTML"`), so that the region, `aria-live="polite"`, stays, and screen readers say what changed. What the API refuses, such as a schedule that isn't one, is the region's content, with the error's icon. Without the script, a button of the form gets the same, as a [form with two actions](#forms) does.
- **A region that loads again on a change,** as the Alerts table (UI-40), for a change that may concern a row that the page doesn't have, such as a new alert, or a filter's: the feed renders each of the API's events as one event of the page's, `changed`, whose data says nothing, and a hidden element of the region gets the region again on it, `hx-trigger="sse:changed delay:500ms"` with `hx-get` and `hx-swap="outerHTML"`, so that a burst of changes loads it once. Its answer may replace other parts of the page out of band, as the side navigation's count (`hx-swap-oob`).
- **A stream that the API refuses** to open, for another reason than the session or a permission, such as a service that's gone or a cluster that's unavailable, can end with one last event, which says why, instead of the browser's retrying it, or loading the page again: its feed's `refused` renders it, and the region closes on it, as a service's logs' viewer does with `end`.
- **Live notices are plain text,** in fragments that templ renders, like every event: a stream never sends HTML that came from data.
- **The styleguide's live page,** `/styleguide/live`, in development, has a live region of the events of the user's projects, such as a playbook run's changes, from `GET /events`. Its switch drops the connection every 3 events (`?drop=3`), to show that the browser reconnects and resumes.

### Forms

A form sits on a panel, at most 448px wide, with 32px between its fields and a button set at the end:

```templ
<form method="post" action="/invites" class="panel max-w-md space-y-8 p-4">
	<div>
		<label for="email" class="label">Email</label>
		<div class="relative">
			<input id="email" name="email" type="email" class="field" aria-invalid="true" aria-describedby="email-error"/>
			@icon(iconWarningFilled, "pointer-events-none absolute top-3 right-4 size-4 text-danger")
		</div>
		<p id="email-error" class="error">A user with this email already exists.</p>
	</div>
	<div>
		<label for="role" class="label">Role</label>
		<div class="relative">
			<select id="role" name="role" class="field" aria-describedby="role-help">
				…
			</select>
			@icon(iconChevronDown, "pointer-events-none absolute top-3 right-4 size-4")
		</div>
		<p id="role-help" class="helper">A project role applies only in its project.</p>
	</div>
	<div class="flex gap-px">
		<button type="button" class="btn btn-secondary">Cancel</button>
		<button type="submit" class="btn btn-primary">Send invite</button>
	</div>
</form>
```

- **`textField(f formField)`** renders a text, email or password field as above, from its id, name, label, type, value, `autocomplete`, hint, error, and whether it's required. A field for a value that machines read as it's typed, such as an address or a user name, sets `verbatim`: browsers neither capitalize it nor check its spelling, as phones' keyboards would. `inputMode` is the keyboard that a phone shows for it, such as `numeric` for a port, which stays a text field: a number field has spin buttons, and its own check, whose message isn't the page's. `list` is the id of a `datalist` whose values it suggests, such as a job's time zones ([Fields](#fields)).
- **`selectBox(f selectField)`** renders a select as above, from its id, name, label, options, each a value and its label, the value that's selected, hint, and error, as a text field's. A select with groups of options, as the styleguide's, is still written out, as above.
- **`textArea(f formField)`** renders a text area, 4 rows tall unless the field's `rows` says otherwise, from the same, but for the type. Browsers post its line breaks as CRLF, so its handler passes the value through `lineFeeds`, and the API gets LF. A field for code, such as a private key, sets `code`: its text is `font-mono text-code-02`, and the browser doesn't check its spelling.
- **`staticField(label, value, hint)`** shows a value that the form can't change, such as a project's cluster, or a role's scope once it exists, where a field would be: its label, the value, and its hint, if it has one.
- **`radioGroup(f radioField)`** renders radio buttons, for one of a few choices that each need a line on what they mean, such as Create project's project type: a `fieldset`, whose `legend`, in `.label`, is their label, with the group's hint, or its error, under it, which the fieldset's `aria-describedby` names; then each choice, its radio, `<id>-<value>`, then its label, and the line under it, which the radio's `aria-describedby` names. The one whose value is the field's is checked. A choice among more, or that needs no explaining, is a select ([Fields](#fields)).
- **`checkbox(c checkField)`** renders a checkbox ([Fields](#fields)), from its id, name, value, hint, and whether it's checked, with the component's children as its label. Checkboxes that answer one question, such as a role's permissions, or a member's roles, are a `fieldset`, whose `legend`, in `.label`, is their label, with their hint or their error under it, which the fieldset's `aria-describedby` names. The form posts the value of each checked box under their name, so the handler reads them all, `r.PostForm["permissions"]`; with none checked, the post has none.
- **`roleChoicesField(c roleChoices)`** renders the roles of a form that grants them, such as a member's, as such a fieldset: a checkbox for each role that `newRoleChoices(roles, chosen, hint)` is given, in their order, labeled with its name, with its description as its hint, and checked if its ID is in `chosen`. The form posts the IDs as `role_ids`, which `postedRoleIDs` reads, each once.
- **Roles in groups,** such as an invite's, which grants platform roles and roles in projects, are a fieldset of fieldsets. `rolesFieldset(hint, err)` is the roles' fieldset, with their legend and their hint or their error, and its children are a `fieldset` for each group, whose `legend`, in `text-heading-compact-01`, names it: Platform, then each project. A role that's in more than one group posts its group too, `<project_id>:<role_id>`, and its checkbox's id has both, so that each id is unique. `roleChoicesField` is `rolesFieldset` with a single group, which needs no legend of its own.
- **A built-in's typed parameters** (RUN-11) are a fieldset, with the class `group`, of `paramInputs(fields)`, made by `newParamFields` from the API's parameters: a checkbox for a bool, a text field for a string or an int, radio buttons for an enum, a select of the secret variables' names for a secret, or a text field for a name when the viewer may not list them, a fieldset with a 2px `line` rule at its left for an object, a text area for a list of strings, a line each, or a map, a `name = value` a line, and for a list of objects a panel for each row, with its label, such as Database 1, and Remove, a small danger ghost button, then Add database, a small ghost button. Add and Remove are submit buttons, `name="param-op"`, with `formnovalidate`: they post the form, which comes back with a row more or less, and start nothing, so the page needs no script. A field that applies only for some values of an enum, such as an S3 repository's bucket, is `hidden`, and `group-has-[#<radio>:checked]:block` for each of those values' radios, so it shows as the radio is checked, with CSS alone; it posts all the same, and the handler leaves it out. A field below another has no `required`, which a hidden field would make the browser refuse.
- **Every field** has a label, and its hint or its error is tied to it with `aria-describedby`. A field that may be empty says so in its hint, "Optional. Up to 10,000 characters.", never in its label.
- **A field with an error** has `aria-invalid="true"`, the icon, and the error in place of its hint. The error says what's wrong, and how to fix it when that isn't plain. When a post fails, the page shows an error notice above the form too, which says what to do: "Fix the error below and try again."
- **Forms post** to the master only: the Content-Security-Policy's `form-action 'self'` lets them post nowhere else, and `http.CrossOriginProtection` refuses posts from other sites (DESIGN §13). A post that works answers 303 to the page that shows its result, with a flash that says what it did ([Flashes](#flashes)), so that reloading the page doesn't post again. A post that fails renders the form again, with its errors and the values that were entered, and answers 422, or the API's status when the API failed ([Calling the API](#calling-the-api)).
- **Secrets never come back:** a form that fails keeps what was entered, but never a password, a token, a private key or a secret value, nor a value that the post was to make secret. Where the secret is long to type again, as a pasted private key is, its field's hint says why it's empty: "Paste the private key again: no page shows one, not even the one that you just pasted." A password's does too, as a registry's: "Type the password again: no page shows one, not even the one that you just typed." So does a variable's secret value, after the field's error, if it has one, since the error replaces the hint: "Type the value again: no page shows a secret one, not even the one that you just typed." A saved secret shows as Set or Not set, or as the Secret tag, for a variable's value, and its form's field, such as New password or New value, replaces it, or keeps it when left empty, which its hint says.
- **A secret that the API shows once,** such as a new join token, or a service's webhook URL, shows on the page that the post goes to (303), once: the post puts it in a cookie of its own that only this process can open, encrypted, `seal(name, v)`, which that page reads and deletes. So the secret is in no URL, nor in the history, and a reload neither shows it again nor posts again. The page says so, "Copy it now: no page shows it again", with a copy button beside the secret, in `font-mono`, which breaks anywhere. Where the post replaces a secret, as Rotate webhook does, its form posts the ID of the one that its page showed, `expected`, so that a post from a page that's out of date, as Create webhook from a drawer opened before someone else created one, replaces nothing: the page says that the webhook changed. A webhook's URL comes with how to set it up, where it goes: each registry's settings, and a CI's command, with its own copy button.
- **A form with two actions,** as Add registry's, which tests the credentials or adds the registry, has a submit button for each, in a button set that wraps where the form is too narrow for both, `flex flex-wrap gap-px`. The one that saves nothing, Test credentials, comes first, so that Enter presses it, and has a `name`, `test`, which only the button that posts the form sends: the handler tells them apart with `form.Has("test")`. Likewise, the one that does less comes first: a revision's Restore, then Restore and deploy, `name="deploy" value="true"`, which restores it and deploys it too. A job's form (UI-52) has two that save nothing, before Create job: Show next times, which comes first, and Fill in schedule, which fills the schedule in from the presets; each posts the form to its own path with the anchor of its part (`formaction`, `#schedule-preview` and `#job-schedule`), as a note's Find and Preview do, so that the page that answers shows that part.
- **Text that someone else chose, and that the viewer decides by,** such as the name that a client gives itself in a device login, says whose word it is, in the field's hint: "What the client says about itself. Nothing checks it." It's plain text, cut to a sensible length, in a `bdi`, so that it can't reorder the text around it (`clientText`, `clientClaim`).
- **A failed post's page** renders at the post's path. Where that path has no page of its own, as `/account/profile`, its handler sets `p.path`, where the theme switch sends the browser back, to the form's page, such as `/account`. A form that posts to its own page's path, as Create project's does to `/projects/new`, needs no change.
- **A form in steps,** as Add server's, posts each step to a path of its own, and the answer to a step's post is the next step's page, which carries what the steps before it took in hidden fields, `hiddenInput(name, value)`, and posts them again. Its Back is a link to the first step's page, filled in from its query, `/projects/{id}/servers/new?address=…`, so going back posts nothing; the pages of its posts set `p.path` to it too. A post that fails renders the step whose fields are at fault: the first, filled in, when the server can't be reached as it says.
- **Deleting what can't be undone,** such as a project, takes a page of its own, below the page that links to it: `/projects/{id}/settings/delete`. It says what goes. Where the API takes the resource's name to confirm, as it does a project's, the form asks for it, `Type “genomics” to confirm`; where it doesn't, as for a role, the form shows what it deletes, with `staticField`. Its button is a danger ghost button ([No solid danger button](#deviations-from-carbon)). Once it's done, the browser goes to the list, with a flash.
- **Removing someone,** such as a member from a project, takes a page of its own too, though it can be undone: `/projects/{id}/members/{user_id}/remove`, which shows who goes, and what they hold, with `staticField`. The page that links to it, as the one that links to a delete page does, ends with a section that says what it does, with a danger ghost link. Where the viewer is the one who'd go, the words say so: Leave project, rather than Remove member. Removing a user from the platform can't be undone, so its page, `/admin/users/{id}/remove`, asks for their email address too, typed in, `Type “ada@example.com” to confirm`, as a delete page asks for a name, though the API takes no confirmation: the page compares the two, ignoring case and the spaces around it. Where the viewer may not remove the user, as themselves, the page has a notice in place of the form, which says why.
- **A post that starts something,** such as a run or a deployment, carries an idempotency key, in a hidden field that its page makes, which the handler sends as the API's `Idempotency-Key`, so that a post that's sent again, as after a timeout, starts nothing else; the form is a `busy-form`. A post that fails renders the form again with the same key, since the API keeps only what succeeded. A deploy posts the revision that the page showed too, `expected_revision`, so that a revision saved since is refused, and the page says so, rather than deploying what the user didn't see.
- **Removing from the cluster,** a stack's, takes a page of its own, `/projects/{id}/stacks/{stack_id}/remove`, and is worded and placed apart from deleting the stack: removing takes what runs out of the cluster and keeps the definition, while deleting forgets the definition and never touches the cluster. The stack's page has a section for each, Remove from the cluster first. As the API takes the stack's name to confirm, the form asks for it, `Type “hello” to confirm`, and a wrong one shows under the field. Its Forget checkbox, for a cluster that's gone for good, says that nothing is then removed.
- **Revoking access,** such as a worker's or a join token's, takes a page of its own too, as removing someone does: `/projects/{id}/workers/{worker_id}/revoke`, which shows what's revoked, with `staticField`, and says what revoking does: a revoked worker is disconnected and stops, and a revoked token registers no more workers, while those that it registered stay. A worker's page ends with Revoke worker's section, with a danger ghost link; a list of tokens has Revoke on each active one's row, a small danger ghost link to the page. Where there's nothing left to revoke, the page says so, with a link back, in place of the form.

### Trees

A tree shows what holds what, as a Kubernetes project's Cluster page shows each namespace and its workloads (DESIGN §13), and reads like a Swarm project's, whose stacks hold their services (UI-55). Its top level is disclosures, as the stacks' are on a Swarm project's Cluster page: `details.filters` on a panel, whose summary, 48px at least, grows and wraps on a phone (`h-auto min-h-12 flex-wrap py-2`), and holds the item's name, its tags and one status, such as Degraded; each starts closed, and is kept open or closed across a live region's swaps, and from one visit to the next, by `keep-open`, with its `store`, and its `data-key`. Inside one, a line of facts, a `dl` as a stack's, then each level is a table, as a stack's services are ([Lists](#lists)): one row an item, its name, a link to its drawer or its page, its facts and its status in columns, so that they compare down a column, and its action, such as a workload's Logs, at the end of its row. The first level's table has no heading, as a stack's services' hasn't; each other one has its heading, `text-heading-compact-01`. The tables have no panel of their own, since the disclosure is one, and each scrolls in its own box (`overflow-x-auto`), so the page never scrolls sideways on a phone. **An item's children are in its drawer,** as a table too, on a panel, as a service's tasks are in its drawer, never on the page: a workload's pods, a CronJob's Jobs. Only children that have no item of their own, such as pods of no workload, get a table of their own on the page. An address in a cell, such as a Service's cluster IP, is `copyableAddress`, whose element ID stays the same across the swaps, so that its copy button keeps working (UI-54). `/styleguide` shows one.

### Lists

A list of resources is a table on a panel, which scrolls sideways when it doesn't fit:

```templ
<div class="panel overflow-x-auto">
	<table class="table">
		<thead>
			<tr>
				<th scope="col">Email</th>
				<th scope="col">Roles</th>
				<th scope="col">Status</th>
				<th scope="col">Expires (UTC)</th>
				<th scope="col"><span class="sr-only">Actions</span></th>
			</tr>
		</thead>
		<tbody>
			for _, inv := range invites {
				<tr>
					<td>{ inv.email }</td>
					<td>
						<span class="flex flex-wrap gap-1">
							for _, role := range inv.roles {
								<span class="tag">{ role }</span>
							}
						</span>
					</td>
					<td>
						@statusLabel(inv.status, inv.label)
					</td>
					<td class="font-mono text-code-02 whitespace-nowrap">
						@timestamp(inv.expires)
					</td>
					<td class="py-0 text-right whitespace-nowrap">
						<form method="post" action={ templ.SafeURL(inv.revokePath()) }>
							<button type="submit" class="btn btn-sm btn-danger-ghost">
								Revoke<span class="sr-only">{ inv.rowName() }</span>
							</button>
						</form>
					</td>
				</tr>
			}
		</tbody>
	</table>
</div>
```

- **Every column** has a `th scope="col"`. The actions' column has no visible header, so its header is `sr-only` text.
- **Values:** roles are tags, states are statuses, and timestamps ([Timestamps](#timestamps)) and IDs are `font-mono text-code-02` on one line. An empty value is "—". Where "—" could be the value itself, as a variable's could, the value's place says in `muted` text why it has no value to show: Empty for an empty one, and Hidden for one that the viewer may not see; a secret one is the Secret tag ([Tags](#tags)).
- **A row's name** links to the resource's page, when it has one that the viewer may open, with `.link`, and breaks anywhere (`wrap-anywhere`), so that a long name doesn't widen the table. Its header is `min-w-48`, so that on a narrow screen its column stays 192px wide, and the table scrolls, rather than squeezing the name to its header's width. Another column of text that breaks anywhere, such as a member's email address, is the same: `wrap-anywhere`, under a `min-w-48` header.
- **The viewer's own row,** in a list of users, such as a project's members, has the You tag after their name ([Tags](#tags)).
- **An empty list** is a line of `muted` text in place of the table, which says so, and how to get one, for what the viewer may do: "You aren't a member of any project yet. Ask a project's owner to add you."
- **Actions** are small ghost buttons at the end of the row, and danger ghost buttons for those that destroy something. An action that changes something is a form's button, which posts to the row's path, such as `/admin/invites/{id}/revoke`. An action that opens a page, such as a service's Logs on the Cluster page (UI-56), is a link that looks the same, `a.btn.btn-sm.btn-ghost`, in a column of its own that's left out for those who may not use it.
- **A filter** of a list, such as the invites' or the users' by status, is a switch of links above the table, `linkSwitch` ([Content switcher](#content-switcher)): All, then each value, each to the list with the value in its query, `?status=pending`, which the page passes on to the API. A value that the list doesn't know shows All. A row's form posts the filter too, so the list that it goes back to keeps it, and an empty list says what it lacks: "No invites are pending."
- **Filters,** where a list has several, as the audit log has, are a form above it that gets the list, `method="get"`, so that a filtered view is a link too. The form is in a disclosure on a panel, `details.filters`, which is open while a filter is set: its 48px summary says Filters, after the `chevron--down` icon, which points right while it's closed, and the form ends with Clear, a link to the list without a query, and Apply filters. The form sends its empty fields too, so the handler answers a query that isn't as its own links write it with a 303 to the one that is, which has only the filters that are set. A filter that's wrong, such as a time that isn't one, is a form's error: it shows under its field, with an error notice above the filters, and the page answers 422, without the list.
- **A list too long to read whole,** as the audit log is, shows a page at a time, rather than every page, as `listAll` reads them ([Calling the API](#calling-the-api)): 50 rows, newest first, then, after the list, Older events, a ghost button's link to the page that starts at the API's `next_cursor`, and on the pages after the first, Newest events, back to it, both with the list's filters. An empty page says what it lacks: "There are no older events."
- **A list whose rows open in place,** as the audit log's events, whose details don't fit in a row, is a `ul` of `details`, one a row, with a table's columns, rather than a table: each `summary` is a grid of the columns, `.event-cols`, which the header row above them has too. The header is for the eye only, `aria-hidden`, so each cell starts with its column's name in `sr-only` text, which screen readers read as they would a table's header: "Actor ada@example.com". A summary is 40px at least, `muted`, and `fg` under the pointer and once open, and it starts with the `chevron--down` icon, which points right while it's closed. The details are a `dl`, then the links that filter the list by the row, such as Events by this actor. The columns are fixed but one, which takes what's left, and the list is at least `min-w-202` wide, so that on a narrow screen it scrolls sideways in its panel, as a table does; the panel is `relative`, so that the `sr-only` text scrolls with it. A value breaks where it reads best: `breakable(parts)` writes a `<wbr>` between its parts, so that an action breaks after its dot, `role_binding.|granted`, and an email address before its @.
- **A list that stacks on a phone,** as the alerts' (UI-40), the GitOps pages' (UI-42) and the notes' (UI-41, `.note-cols`), whose rows don't fit a phone's width even as they scroll, is a `ul` in a panel whose rows are a grid of a table's columns from `md` or `lg` up, a class of its own that sets them, such as `.git-delivery-cols`, and stack their cells below, each starting with its column's name, `text-label-01`, which only screen readers read once the columns show (`lg:sr-only`). Above the rows, a header row with the columns' names, `bg-line`, `text-heading-compact-01`, shows from the same width, `aria-hidden`, as the cells name themselves. `/styleguide` shows one.
- **A row's buttons name the row** for screen readers, whose list of buttons would otherwise read "Revoke" once a row: `sr-only` text after the label, the row's `rowName()`, makes it "Revoke the invite to ada@example.com".

## Themes

The header's switch offers System, Light and Dark. System follows the operating system's preference.

- **The cookie:** `POST /theme` keeps Light or Dark in the `theme` cookie, for a year, and deletes it for System. Then it sends the browser back to the page (DESIGN §13).
- **The page** renders the theme as `data-theme="system|light|dark"` on `<html>`, and as a `color-scheme` meta element: `light dark`, `light` or `dark`. app.css's base layer sets the same `color-scheme` from `data-theme`, and each token's `light-dark()` follows it.
- **No flash:** browsers apply the meta element before any style loads, so a dark page doesn't flash white while the browser build compiles. They also draw their own parts, such as scrollbars and a select's list, in the theme.
- **No script:** the switch is a form, and the pressed button, by `aria-pressed`, is the current theme.
- **Don't use `dark:`.** Tailwind's `dark:` variant follows the system's preference, not the switch. Use the tokens, which follow both.

## Browsers

The UI needs Chrome 123, Firefox 128 or Safari 17.5, or later, which came out between March and July 2024, for two reasons:

- **Tailwind v4** needs Chrome 111, Firefox 128 or Safari 16.4, for cascade layers, `@property` and `color-mix()`.
- **`light-dark()`**, which every color token uses, needs Chrome 123, Firefox 120 or Safari 17.5.

The browser build polyfills neither. In an older browser, the page renders without its styles or without its colors.

## Accessibility

The target is WCAG 2.2 at level AA.

- **Contrast:** 4.5:1 for text, and 3:1 for what shows a component or its state, in both themes. A test checks each pair ([Contrast](#contrast)).
- **Not by color alone:** a status has an icon and a label, an invalid field an icon, an outline and a message, a checked checkbox a checkmark, and a notice an icon and its text.
- **Landmarks:** every page has a `header` and a `main`, and a signed-in user's pages have the side navigation, a `nav` named Main, between which screen readers move. They meet 2.4.1, Bypass Blocks (WCAG's technique ARIA11), so there's no skip link. Each page has one `h1`, then `h2`s. The title of a section of the side navigation names its list of links.
- **Names:** every field has a visible label, and its hint or error through `aria-describedby`. `aria-invalid` marks an invalid field. Icons are hidden from screen readers. A column without a visible header has `sr-only` text, and so does a row's button, which names its row ([Lists](#lists)).
- **Focus:** a 2px `accent` outline shows which control has the keyboard's focus. It's inside fields, the header's name and actions, the side navigation's links, the project switcher's summary and the switches' items, 1px outside checkboxes, and 2px outside buttons. Links in the content are underlined, with a 1px outline, as Carbon's are. Fields show it on a click too, as Carbon's do. Never remove it ([Tailwind](#tailwinds-browser-build)).
- **Notices:** `role="alert"` for errors and warnings, and `role="status"` for success and information.
- **The theme switch** is a group named Theme, whose buttons say by `aria-pressed` which theme is on. Create role's scope is a group named by its label, Scope, whose links say by `aria-current` which form is on.
- **The project switcher** is a `details`, whose summary browsers expose as a button that says whether it's open, and which Enter and Space open.
- **Targets:** the smallest controls, small buttons and the switches' items, are 32px tall, over the 24px of 2.5.8. Checkboxes are 16px, as Carbon's, and their labels toggle them too; a 24px circle on a box reaches neither its label, 8px off, nor another checkbox's row, 12px off at least, as 2.5.8's exception for spacing asks. Radio buttons are 18px, and their labels check them too; their rows are 16px apart, with a line under each label, so a 24px circle on one reaches no other.
- **Language:** `<html lang="en">`.
- **Motion:** none. Nothing animates.

## Deviations from Carbon

- **Layers** are VS Code's: in dark, panels, the header and the side navigation are darker than the page, where Carbon's dark layers get lighter as they rise.
- **The current page's link** in the side navigation is filled with `hover`, where Carbon's is `$background-selected`, a step darker than its hover. There's no token for selected: the `accent` bar and the semibold `fg` text tell it from a link under the pointer.
- **The side navigation doesn't collapse.** Carbon's hides behind a menu button below 1056px. Here it's always shown, and stacks above the content below 768px, so it needs no script.
- **The project switcher is a `details`** at the top of the side navigation, so it needs no script either. Carbon's side navigation opens a menu with a button that a script expands, and its UI shell switches between products in a panel of the header.
- **One fill for fields.** Carbon fills a field a step lighter than the layer that it's on, `$field-01` or `$field-02`. Here every field is `field`: the page's color in light, and a shade darker than a panel in dark. Its bottom border, at 3:1 or more against both, marks it.
- **No solid danger button.** White on dark `danger` is 2.65:1, under 4.5. An action that destroys something is a danger ghost button, which fills with `danger`, with `page` text, under the pointer.
- **Buttons' focus outline is outside them,** 2px off. Carbon draws it inside: 2px of `$focus`, then a 1px ring of `$background`. In light, `accent` is the primary button's own color, so here the page shows between the button and the outline.
- **Content switchers have no dividers.** Carbon divides a content switcher's items with `$border-subtle`.
- **A content switcher may be links,** each to the page of its choice, as Create role's scope is. Carbon's switches what a page shows, with a script.
- **Hovered rows keep their dividers.** Carbon turns a hovered row's borders into its hover color.
- **Tags don't truncate.** Carbon's stop at 208px; the roles that tags show here are short.

## Carbon v12

Carbon v12 rounds corners, and its `enable-v12-release` flag previews that: 4px on fields, selects, tags and inline notifications, and pills for buttons. To preview it here, change the radius tokens in app.css's `@theme`:

```css
--radius-box: 0.25rem;
--radius-field: 0.25rem;
--radius-button: 9999px;
--radius-tag: 0.25rem;
```

Components use only these tokens, so nothing else needs to change. `--radius-box` rounds panels too, which Carbon's flag doesn't touch.

## Tailwind's browser build

The UI compiles its CSS in the browser, with Tailwind's browser build (DESIGN §13), which differs from the CLI:

- **What it compiles:** `<style type="text/tailwindcss">` elements, on every page load. The layout inlines app.css in one. The build adds the CSS that it compiles as one `<style>` element, which is why the Content-Security-Policy allows inline styles.
- **Order:** the style goes before the build's script, and no page adds another. The build compiles a style as soon as the parser adds it, even if only half of it has arrived, and one failed compile leaves the page without styles until it's loaded again.
- **Classes:** it finds them in the page, and watches for new ones, so classes that htmx or a script adds get styles too. Still, write every class out in full, never built from parts such as `"text-" + kind`, so that a search for a class finds all its uses, and a build step could find them too.
- **`@import`:** the build imports Tailwind itself into a style without an `@import`, and fails on any other, since it never fetches anything. app.css's first line, `@import "tailwindcss";`, is for editors, and the layout leaves it out.
- **Editors:** Tailwind's tooling finds app.css by that line. For its completions in `.templ` files, map templ to HTML; in VS Code, `"tailwindCSS.includeLanguages": { "templ": "html" }`.

Tailwind v4's surprises, so far:

- **`outline-none`** sets the outline's style to none, which a later `focus:outline-2` doesn't undo, so the element never shows an outline. To hide an outline until focus shows it, use `outline-hidden`.
- **`aria-invalid:`** doesn't exist; Tailwind's `aria-*` variants cover only some attributes. Use `aria-[invalid=true]:`, or a selector, as `.field[aria-invalid="true"]` is.
- **`--text-*: initial`** also clears `--text-shadow-*`, which shares its prefix, so the `text-shadow-*` utilities don't exist.
- **Quarter steps** compile: `pl-3.25` is 13px.
- **`hover:`** applies only under `@media (hover: hover)`. app.css's `@variant hover` does the same.
- **Specificity:** `.switch button:hover` and `.switch button[aria-pressed="true"]` tie, so the rule that comes later wins. The pressed button's rule comes last in app.css, so the pressed button keeps its colors under the pointer, and so does the current link, by `.switch a[aria-current="page"]`, which comes after `.switch a`.

## Changing the design system

- **Run it:** start the master in development, as [README](../README.md#running-the-master) says, and open `/styleguide`. To see a change, run `make generate build` and restart the master. In the dev lab ([`dev/README.md`](../dev/README.md)), the master rebuilds itself when a Go file or a file that the UI embeds changes, and `make web-watch`, on your machine, regenerates a template's Go whenever the template changes.
- **A color:** change the token in app.css's `@theme`, in both themes, and in this guide's tables. `make test` runs `TestContrast`, which checks the pairs above. A new token needs a swatch in `styleguide.go`, and its pairs in `contrast_test.go`.
- **A component:** add its class to app.css's components layer, or a templ component to `components.templ`, with its Go in `components.go`. Show it on `/styleguide`, in each of its states, and describe it here.
- **An icon:** see [Icons](#icons).
- **A vendored package:** change its pin in `vendor.sh`, both the version and the integrity, which `npm view <package>@<version> dist.integrity` prints. A CodeMirror package's version must satisfy the others' dependencies too, which `npm view <package>@<version> dependencies` prints. Run `make web-vendor`, and commit what it changes. CI never downloads them ([CONTRIBUTING](../CONTRIBUTING.md#tools)).
- **Check it:**
  - `make check`, which runs the UI's tests with the rest;
  - `/styleguide` in a browser, in Light, in Dark, and in System under each of the system's preferences;
  - hover each control, and move through the page with Tab: every control shows its focus outline;
  - the browser's console stays empty: a style or a script that the Content-Security-Policy refuses shows there, and so does a style that the browser build can't compile.

## Credits and licenses

The UI ships these, each with its license, which the master serves with the static files, under `/static/<hash>/`:

| What | Package | Version | License | Its text |
| --- | --- | --- | --- | --- |
| Tailwind CSS's browser build | `@tailwindcss/browser` | 4.3.5 | MIT, © Tailwind Labs, Inc. | `vendor/tailwindcss-browser-LICENSE.txt` |
| IBM Plex Sans | `@ibm/plex-sans` | 2.0.0 | SIL Open Font License 1.1, © 2017 IBM Corp., with Reserved Font Name "Plex" | `fonts/OFL.txt` |
| IBM Plex Mono | `@ibm/plex-mono` | 2.5.0 | the same | `fonts/OFL.txt` |
| Carbon's icons, changed as [Icons](#icons) says | `@carbon/icons` | 11.93.0 | Apache License 2.0, IBM | `vendor/carbon-icons-LICENSE.txt` |
| htmx | `htmx.org` | 2.0.11 | BSD Zero Clause License | `vendor/htmx-LICENSE.txt` |
| htmx's SSE extension | `htmx-ext-sse` | 2.2.4 | BSD Zero Clause License, © 2023 Alexander Petros | `vendor/htmx-ext-sse-LICENSE.txt` |
| xterm.js, its ES module, `vendor/xterm.js`, and its stylesheet, `vendor/xterm.css` | `@xterm/xterm` | 6.0.0 | MIT, © 2017-2019 The xterm.js authors, © 2014-2016 SourceLair Private Company, © 2012-2013 Christopher Jeffrey | `vendor/xterm-LICENSE.txt` |
| xterm.js's fit addon, its ES module, `vendor/xterm-addon-fit.js` | `@xterm/addon-fit` | 0.11.0 | MIT, © 2019 The xterm.js authors | `vendor/xterm-addon-fit-LICENSE.txt` |
| CodeMirror 6, its YAML language, and the packages that they import, bundled into `vendor/codemirror.js` by esbuild 0.28.1 | the list below | the list below | MIT, © Marijn Haverbeke and others, each package's own | `vendor/codemirror-LICENSE.txt` |

The code editor's bundle is built from these packages, each pinned in `vendor.sh` with its integrity. Their versions satisfy each other's dependencies, and each was at least two weeks old when it was pinned:

| Package | Version |
| --- | --- |
| `@codemirror/autocomplete` | 6.20.4 |
| `@codemirror/commands` | 6.11.1 |
| `@codemirror/lang-yaml` | 6.1.3 |
| `@codemirror/language` | 6.13.1 |
| `@codemirror/lint` | 6.9.8 |
| `@codemirror/search` | 6.7.2 |
| `@codemirror/state` | 6.7.6 |
| `@codemirror/streamparser` | 6.0.0 |
| `@codemirror/view` | 6.43.15 |
| `@lezer/common` | 1.5.6 |
| `@lezer/highlight` | 1.2.5 |
| `@lezer/lr` | 1.4.12 |
| `@lezer/yaml` | 1.0.4 |
| `@marijn/find-cluster-break` | 1.0.4 |
| `crelt` | 1.0.7 |
| `style-mod` | 4.1.5 |
| `w3c-keyname` | 2.2.8 |

`internal/web/codemirror.js` is the bundle's entry: what `code-editor.js` imports of them. `vendor.sh` puts the packages in a `node_modules` of their own, and runs esbuild, a Go program that `go run` builds at its pinned version, so the bundle needs no Node. To upgrade a package, change its version and its integrity in `vendor.sh`, check its dependencies against the others', and run `make web-vendor`.

- **The colors** are Tokyo Night's (MIT, © 2018-present Enkia), as app.css says, some adjusted ([Where they come from](#where-they-come-from)).
- **The rules** follow IBM's Carbon Design System. The UI uses no code of Carbon's but its icons.
- The license texts are in `internal/web/static`, beside the files. The fonts are unchanged, and `vendor.sh` checks that both families have the same license.
