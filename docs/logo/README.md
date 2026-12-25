# Open Streamer logo

The blue and green set of the logo, chosen to match the console's colours.
`light` files go on a light background, `dark` files on a dark one. The name
in the logo is drawn as paths, so no font is needed.

| Path                                            | Use                                                                              |
| ----------------------------------------------- | -------------------------------------------------------------------------------- |
| `logo/logo-{light,dark}.svg`, `.png`            | The mark with the name, still. For static docs, such as a README.                |
| `logo/mark-{light,dark}.svg`, `.png`            | The mark alone, still, from 48 px up.                                            |
| `favicon/mark-small-{light,dark}.svg`           | The mark alone, still, drawn for less than 48 px.                                |
| `favicon/favicon.svg`                           | The browser tab's icon. It follows the system's light or dark theme by itself.   |
| `favicon/favicon.ico`, `favicon-{16,32,48}.png` | The same for older browsers.                                                     |
| `app-icon/`                                     | `apple-touch-icon.png`, `icon-192.png`, `icon-512.png`, `icon-maskable-512.png`. |
| `animated/mark-animated-{light,dark}-96.webp`   | The mark, animated, 96 x 96, about 160 KB. For a header at 32 or 40 px.          |
| `animated/mark-animated-{light,dark}.webp`      | The same at 256 x 256, about 315 KB.                                             |
| `animated/logo-animated-{light,dark}.webp`      | The mark with the name, animated, 720 x 162, about 250 KB.                       |
| `mono/`                                         | One-colour versions.                                                             |

The documentation site carries copies of `favicon/favicon.svg`,
`favicon/mark-small-{light,dark}.svg` and `animated/mark-animated-{light,dark}-96.webp`
in `internal/docsite/assets/`. When one of them changes here, copy it there too:
`go test ./internal/docsite/` fails while they differ.

Every animation is 4.8 seconds long, loops without end and has a transparent
background. Show the still file instead to a reader who asks for reduced motion.
