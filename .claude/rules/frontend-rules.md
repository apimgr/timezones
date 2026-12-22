# Frontend Rules (PART 16)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

## CRITICAL - NEVER DO

- Never make JavaScript, client-side rendering, or a service worker necessary for core pages, navigation, forms, content, or CRUD.
- Never add inline CSS/JavaScript, inline event handlers, JavaScript frameworks, bundlers, `innerHTML`, `eval`, or unapproved JavaScript files. Do not exceed the shared/scoped JavaScript budgets or use features outside the closed list.
- Never hardcode colors, component dimensions, spacing, or motion outside the token layer; use unlayered CSS, ID selectors, `!important` outside the two documented exceptions, physical direction-specific properties, or page-specific lookalike components.
- Never omit the shared page shell, skip link, one `<main>`, one page `<h1>`, accessible names, visible focus, or the required footer. Never put Help, About, Privacy, Terms, Preferences, or API docs in application navigation.
- Never render untrusted operator content without the specified sanitizer, allow operator content to link to `/server/contact`, or put a user's private data/credentials in service-worker caches by default.
- Never apply CSRF checks to `/api/**`; never omit CSRF validation from a mutating public frontend request that does not use a Bearer header.
- Never combine wildcard CORS (`*`) with credentials or let JavaScript decide cookie consent, theme, language, or server-known state.

## CRITICAL - ALWAYS DO

- Use Go `html/template` and server-rendered pages. Build the HTML form → POST → redirect path first; JavaScript is a progressive enhancement. Use the shared frontend and API contracts for user-facing routes and keep both views on the same backend data/validation.
- Follow content negotiation: an explicit supported `Accept` media type wins; frontend defaults are HTML, recognized HTTP tools get formatted text, text browsers get no-JS HTML, and the project CLI gets JSON.
- Use the shared page shell, public layouts, navigation registries, reusable components, and design tokens. Every page has one main landmark and one `<h1>`; `/server/*` pages follow the common shell and navigation rules.
- Build mobile-first with only the named `base`, `sm`, `md`, `lg`, and `xl` breakpoints. Use container queries for components, one container per page, layout patterns by page kind, logical properties, and 44×44 px touch targets below `md`.
- Support dark, light, and auto themes with server-rendered theme state and shared tokens. Keep WCAG contrast, keyboard operation, visible focus, semantic HTML, labels, errors, reduced motion, RTL, and no-JS behavior intact.
- Follow the CSS cascade layers and component/class/token maps in PART 16. Reuse components before creating new ones; declare and test project-specific components and scoped JavaScript in IDEA.md.
- Implement accessible empty, loading, error, success, disabled, and selected states. Use native HTML validation first, inline accessible errors, and POST/GET forms that work without JavaScript.
- Keep the PWA installable, but register a worker only for an installed app or an IDEA-defined push/sync contract. Serve `/sw.js` reliably; discover/activate updates per the handover contract, and recover from restarts without hanging. API requests are not intercepted or queued by the worker by default.
- Keep `app.js` and scoped scripts within their line budgets. Scripts only enhance existing HTML/CSS behavior; no polling for server-renderable content, no client-side routing, and no localStorage source of truth for server-known values.
- Render operator branding through `operatorHTML`; apply the specified format-specific sanitization, language fallback, placeholder substitution, and 256 KiB limit. About, Privacy, and Terms extend/override built-in content as specified; never replace the required application footer.
- Serve the required standard pages and public discovery files from real project content. Keep `/sitemap.xml`, `/feed.xml`, `/rss.xml`, robots rules, SEO metadata, OpenAPI/GraphQL pages, and links synchronized; sitemap contains only allowed public frontend pages.
- Default CORS to `*` without credentials. When credentials are enabled, use explicit origins only. Validate frontend POST CSRF tokens and return `403 CSRF_FAILED` for invalid/missing tokens; use `SameSite=Strict` and the configured secure posture.
- Render themed error pages. If panic recovery or template rendering fails, return a minimal negotiated fallback response with the correct status; the failure handler must itself remain reliable.

## Key Rules

- Every UI element is styled, including form controls and error/empty states. Shared CSS lives in the defined files and layers; each project component has a registry entry and debug-gallery coverage.
- The `theme` cookie is server-readable. `auto` follows the operating system with CSS; theme changes use the server form path, and ordinary JavaScript does not write theme cookies or localStorage.
- Service-worker updates must not strand stale workers or reload during dirty form edits. Ordinary tabs without a worker-required contract unregister prior workers and delete the app's old caches.
- Import uses a native file input and POST multipart form. Export uses a GET response or ordinary link; no JS-only upload/download path except explicitly defined browser-only localStorage data.
- Header/footer/content HTML is sanitized with the field's exact policy; no `<h1>`, scripts, styles, forms, unsafe URLs, or event handlers. Footer customization is additive above the always-rendered application footer.

For complete details, see AI.md PART 16.
