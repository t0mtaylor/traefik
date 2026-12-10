import { ReactElement } from 'react'

// NightOwlLogo — the canonical NightOwl shield logo as a React icon component, for the
// traefik webui Security sidebar (mirrors the react-icons/lia icons used by the WAF/BOOM
// nav entries). The artwork is byte-identical to the in-product SHIELD_SVG
// (/etc/nginx/njs/nightowl.js line 96, == nightowl-tarpit.js), the same mark used on every
// NightOwl gate page and the nightowl.io favicon.
//
// The brand gradient id is namespaced (nightowl-logo-grad) so multiple instances on one page
// — or alongside other inline SVGs — never collide on a duplicate `no-g` id.

export interface NightOwlLogoProps {
  size?: number
  title?: string
}

export default function NightOwlLogo({ size = 20, title = 'NightOwl' }: NightOwlLogoProps): ReactElement {
  return (
    <svg
      width={size}
      height={Math.round((size * 68) / 60)}
      viewBox="0 0 60 68"
      role="img"
      aria-label={title}
      style={{ flex: '0 0 auto', display: 'block' }}
    >
      <defs>
        <linearGradient id="nightowl-logo-grad" x1="0" y1="0" x2="1" y2="1">
          <stop offset="0" stopColor="#ff5fa2" />
          <stop offset="1" stopColor="#ffb347" />
        </linearGradient>
      </defs>
      {/* security shield */}
      <path
        d="M30 3 L55 12 V32 C55 49 44 60 30 65 C16 60 5 49 5 32 V12 Z"
        fill="rgba(255,255,255,0.04)"
        stroke="url(#nightowl-logo-grad)"
        strokeWidth="3"
        strokeLinejoin="round"
      />
      {/* crescent moon (night) */}
      <g transform="translate(13.5,5.4) scale(0.7)">
        <path
          d="M46 13 a6 6 0 1 0 2.6 10.8 a7.2 7.2 0 1 1 -2.6 -10.8 Z"
          fill="url(#nightowl-logo-grad)"
          opacity="0.85"
        />
      </g>
      {/* owl ear tufts + eyes + beak */}
      <g transform="translate(5.4,13.5) scale(0.82)">
        <path
          d="M15 18 V19.5 C15 23 22 22.5 26 24.3 C28 25.2 29.4 25.7 30 27 M45 18 V19.5 C45 23 38 22.5 34 24.3 C32 25.2 30.6 25.7 30 27"
          fill="none"
          stroke="url(#nightowl-logo-grad)"
          strokeWidth="3"
          strokeLinecap="round"
          strokeLinejoin="round"
        />
        <circle cx="22.5" cy="32.5" r="7" fill="none" stroke="url(#nightowl-logo-grad)" strokeWidth="3" />
        <circle cx="37.5" cy="32.5" r="7" fill="none" stroke="url(#nightowl-logo-grad)" strokeWidth="3" />
        <circle cx="22.5" cy="33" r="3.4" fill="url(#nightowl-logo-grad)" />
        <circle cx="37.5" cy="33" r="3.4" fill="url(#nightowl-logo-grad)" />
        <circle cx="20.9" cy="31.2" r="1.2" fill="#000" />
        <circle cx="35.9" cy="31.2" r="1.2" fill="#000" />
        <path d="M30 38 l3.5 4.5 l-3.5 4.5 l-3.5 -4.5 Z" fill="url(#nightowl-logo-grad)" />
      </g>
    </svg>
  )
}
