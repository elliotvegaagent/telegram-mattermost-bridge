# Bridge channel management

## Platform
Web administration panel for the existing Go messaging bridge.

## Users and job
An administrator manages Mattermost ↔ Telegram and Mattermost ↔ Rocket.Chat
channel mappings without editing environment files. The requested scope is a
simple list, add/edit forms, and safe application to separate bridge instances.

## Confirmed constraints
Access through an SSH tunnel, as selected by the user. Existing histories and
threads must not be sent to a different audience after remapping. Existing bots
and credentials remain server-side. No public infrastructure details in source.

## Stack
Existing Go application with embedded HTML/CSS/JavaScript. This is an implementation
choice to avoid a separate frontend build and external assets for a small panel.

## Success
An administrator can inspect routes, verify bot access, save a route, and see
bridge availability. Routes survive restarts. Changed destinations start fresh.
