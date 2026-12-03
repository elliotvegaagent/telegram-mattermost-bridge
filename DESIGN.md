---
name: Bridge administration
description: Compact, readable channel administration with restrained teal actions.
colors:
  ink: "#172e37"
  muted: "#526570"
  line: "#d6e0e3"
  paper: "#fff"
  canvas: "#f3f6f7"
  accent: "#106b64"
  hover: "#0a514c"
  focus: "#2269b3"
  error: "#9a302c"
  warning: "#775112"
  success: "#236447"
  field-border: "#aebec4"
  placeholder: "#697a82"
  button-hover: "#e8eff0"
  table-heading: "#f8fafb"
  row-hover: "#fafcfc"
  success-surface: "#edf5f2"
  error-surface: "#fff0ee"
  warning-surface: "#fbf4e7"
  selection: "#c9e8e2"
  selection-ink: "#123e39"
typography:
  headline:
    fontFamily: 'system-ui, -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif'
    fontSize: "30px"
    fontWeight: 700
    lineHeight: 1.2
    letterSpacing: "-.025em"
  title:
    fontFamily: 'system-ui, -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif'
    fontSize: "19px"
    fontWeight: 700
    lineHeight: 1.3
  body:
    fontFamily: 'system-ui, -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif'
    fontSize: "15px"
    fontWeight: 400
    lineHeight: 1.5
  label:
    fontFamily: 'system-ui, -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif'
    fontSize: "13px"
    fontWeight: 600
    lineHeight: 1.5
  metadata:
    fontFamily: 'system-ui, -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif'
    fontSize: "12px"
    fontWeight: 400
    lineHeight: 1.5
  identifier:
    fontFamily: "ui-monospace, SFMono-Regular, Consolas, monospace"
    fontSize: "12px"
    fontWeight: 400
    lineHeight: 1.5
rounded:
  field: "6px"
  control: "7px"
  surface: "12px"
spacing:
  compact: "8px"
  small: "12px"
  medium: "16px"
  field-gap: "18px"
  section: "20px"
  editor: "22px"
  workspace: "24px"
  page: "36px"
components:
  button-primary:
    backgroundColor: "{colors.accent}"
    textColor: "{colors.paper}"
    rounded: "{rounded.control}"
    padding: "10px 15px"
  button-primary-hover:
    backgroundColor: "{colors.hover}"
  button-secondary:
    backgroundColor: "{colors.paper}"
    textColor: "{colors.ink}"
    rounded: "{rounded.control}"
    padding: "10px 15px"
  button-secondary-hover:
    backgroundColor: "{colors.button-hover}"
  button-quiet:
    backgroundColor: "transparent"
    textColor: "{colors.ink}"
    rounded: "{rounded.control}"
    padding: "10px 15px"
  field:
    backgroundColor: "{colors.paper}"
    textColor: "{colors.ink}"
    rounded: "{rounded.field}"
    padding: "10px 11px"
    width: "100%"
  editor:
    backgroundColor: "{colors.paper}"
    textColor: "{colors.ink}"
    rounded: "{rounded.surface}"
    padding: "22px"
  status-available:
    textColor: "{colors.muted}"
    typography: "{typography.metadata}"
  notice-success:
    backgroundColor: "{colors.success-surface}"
    textColor: "{colors.success}"
    rounded: "{rounded.control}"
    padding: "13px 15px"
  notice-error:
    backgroundColor: "{colors.error-surface}"
    textColor: "{colors.error}"
    rounded: "{rounded.control}"
    padding: "13px 15px"
  notice-warning:
    backgroundColor: "{colors.warning-surface}"
    textColor: "{colors.warning}"
    rounded: "{rounded.control}"
    padding: "13px 15px"
---

# Design System: Bridge administration

## Overview

**Creative North Star: "A clear working surface"**

The established direction is compact, restrained, and readable: light surfaces,
dark slate text, and teal actions. The interface lets an administrator scan
channel mappings and act through explicitly labelled controls. This phrase names
the incumbent direction; it does not introduce a new visual identity.

System typography and native controls keep the panel familiar. Borders and small
changes in surface tone separate information without decorative depth. Russian
interface copy states actions and availability directly. No decorative images,
remote fonts, or runtime frontend dependencies are required.

**Key Characteristics:**
- Quiet light surfaces and restrained teal actions.
- Visible labels, textual states, and a distinct keyboard focus ring.
- Compact data, with monospace reserved for displayed channel identifiers.
- Responsive reflow that preserves field labels and access to actions.

Source of truth: `internal/admin/web/style.css`, `index.html`, and `app.js`.
The frontmatter records implemented values; prose explains their application.
The accompanying sidecar records extensions and component previews.

## Colors

The palette combines cool white and slate neutrals with a deep teal action accent.
Token names in this section refer to the normative frontmatter.

### Primary

- **Deep teal** (`accent`): primary add and save actions, and the input caret.
- **Pressed teal** (`hover`): hover fill on primary buttons.
- **Focus blue** (`focus`): keyboard focus, visually distinct from action teal.

### Neutral

- **Slate ink** (`ink`): headings, field values, primary text.
- **Muted slate** (`muted`): labels in toolbars, supporting text, and metadata.
- **Paper / cool canvas** (`paper`, `canvas`): white work surfaces against the page.
- **Soft divider / field outline** (`line`, `field-border`): container separation
  and a stronger outline around editable fields.
- **Quiet interaction tones** (`button-hover`, `table-heading`, `row-hover`):
  subtle distinctions for hovered controls and scanned table rows.
- **Placeholder slate** (`placeholder`): examples within fields, never labels.
- **Selection pair** (`selection`, `selection-ink`): readable selected text.

### Named Rules

**The Text Before Color Rule.** Availability, errors, and warnings always include
words; colored dots and tinted surfaces reinforce the message.

Use `success`, `error`, and `warning` for semantic feedback, paired with their
corresponding surface tokens in notices. Available backend text remains muted
with a green dot; unavailable and reconnecting states also tint the text.

## Typography

The system sans-serif stack is shared by headings, controls, and prose. There is
no display font. The monospace stack is used for displayed identifiers, with
tabular numerals and wrapping for long strings; editable values retain sans-serif.

- **Headline:** the page heading; use the headline role, reducing to (26px) at the
  compact breakpoint.
- **Title:** the editor heading; use the title role.
- **Body:** general reading and default controls; prose has a maximum width of
  (72ch).
- **Label:** persistent field labels and compact actions. Labels are sentence case.
- **Metadata:** helper copy, platform names, availability, and table headings.
  Table headings use weight (600); route names use weight (650).
- **Brand:** a compact wordmark at (20px), weight (750), with a muted subtitle.

**The Identifier Rule.** Use monospace for channel identifiers in the route list,
not for ordinary labels or surrounding prose.

## Layout

The page container is centered with a maximum width of (1600px) and desktop
padding of (36px). The header is a separate white strip with a bottom divider.
Workspace sections use a (24px) gap. With the editor closed, the list fills the
workspace. With it open above the tablet breakpoint, the list flexes beside an
editor column of (370px).

At viewport widths up to (1100px), the editor moves above the list and both use
one column. Table cells tighten from (20px) to (14px). Form actions retain their
natural width and can wrap.

At widths up to (620px), page padding becomes (24px 16px), the heading and toolbar
stack, and the add action spans the available width. Table rows become stacked
blocks with visible field captions; row edit actions span the row width. Editor
padding reduces from (22px) to (18px). Long route names and identifiers wrap.

Visual evidence comprises `.impeccable/review/desktop-fixed.png` and
`.impeccable/review/mobile-fixed.png`. The latter was verified at an effective
viewport width of (520 CSS px); a (390 CSS px) viewport has not been verified.
Breakpoint behavior below that remains code-derived rather than visually proven.

## Elevation & Depth

There are no shadows. Depth comes from white surfaces on the cool canvas,
one-pixel outlines, dividers, and pale feedback fills. Keyboard focus uses a
solid (3px) blue outline with a (3px) offset; it is a state indicator, not elevation.

**The Flat Surface Rule.** Use borders and tone to separate working areas; do not
introduce decorative shadows or floating layers into this system.

## Shapes

Containers have softly rounded surface corners. Buttons and notices share the
control radius; fields are slightly tighter. Borders are thin and solid. Status
dots are circles of (7px). The route list clips its own surface corners while its
table wrapper permits overflow when needed. Preserve the modest difference
between field, control, and surface radii instead of making every element pill-shaped.

## Components

### Buttons

Primary buttons carry deep teal fill, white text, and a matching border. Secondary
buttons are white with a divider-colored border. Quiet buttons have a transparent
fill but retain the border. All share weight (600) and the control radius.

Hover changes the fill over (150ms ease-out); active presses move down (1px).
Disabled buttons use opacity (.55) and a waiting cursor. Form actions and row
edit controls use smaller type and padding than the main page action. Reduced
motion disables transitions and the press translation.

### Inputs / Fields

Native inputs and selects use the field radius, a stronger neutral outline,
white fill, and minimum height (43px). Labels stay above fields; helper text stays
below. Keyboard focus uses the shared outline. Validation uses native required
fields plus explicit inline messages. Existing route bridge selection is disabled;
form controls are disabled during a pending operation. Do not invent a separate
custom dropdown or error border treatment that the implementation does not have.

### Cards / Containers

The route list and editor share white fill, a thin divider border, and the surface
radius. The editor is an inline region, not a modal. List tools, status, rows, and
footer remain distinct through spacing and horizontal rules.

### Navigation

The header contains a plain text brand link, muted descriptor, and a quiet refresh
button. There is no sidebar, tab bar, or selected navigation state in this surface.
Keep the brand link keyboard-focusable and preserve its compact narrow-screen form.

### Route List

A route name leads each entry, followed by bridge metadata, Mattermost identifier,
external platform and identifier, and an explicitly labelled edit action. A pale
row hover helps scanning. On compact screens the same information becomes stacked
blocks with field captions. Empty and loading states use a centered textual row.
Unavailable bridges disable their edit actions.

### Status and Feedback

Status combines a small dot with explicit availability text. Success and progress
messages use the pale success surface, errors use pale red, and remapping warnings
use pale amber. Live messages are politely announced. Form feedback sits close to
form actions; global feedback sits above the workspace. Closing the editor or
saving returns focus to the add action. Opening it focuses the name field.

## Do's and Don'ts

### Do:

- **Do** preserve visible labels, keyboard focus, and textual status messages.
- **Do** reuse the teal action, neutral surface, and semantic feedback roles.
- **Do** wrap long names and identifiers while keeping their context visible.
- **Do** use system fonts and native controls without external frontend assets.
- **Do** keep reduced-motion behavior and disabled states consistent with the source.

### Don't:

- **Don't** use color alone to convey availability or an error.
- **Don't** add decorative shadows, illustrations, remote fonts, or pill-shaped controls.
- **Don't** replace field labels with placeholders or unexplained icon actions.
- **Don't** describe unverified viewport widths as visually tested.
