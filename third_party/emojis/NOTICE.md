# Emoji shortcode metadata

`internal/emojibridge/standards.json` is generated compatibility metadata (names
and Unicode sequences), without emoji artwork, from:

- Mattermost public model `emoji_data.go`, revision `c740c122498a56b43fdcc84464f1b496c97ecc00`.
  Copyright (c) 2015-present Mattermost, Inc. Apache-2.0; see Mattermost-LICENSE.txt.
- EmojiOne 3.1.2 `emoji.json` (JoyPixels / EmojiOne contributors).
  Non-artwork metadata is MIT licensed; see EmojiOne-LICENSE.md and MIT-LICENSE.txt.

The generator intersects the Unicode sequences and removes presentation selector
FE0F for matching. Runtime versions can differ; an unsupported target still skips
only that reaction. Use `python3 scripts/generate_emoji_aliases.py` to reproduce.

Sources: https://github.com/mattermost/mattermost and
https://github.com/joypixels/emojione/tree/3.1.2 .
