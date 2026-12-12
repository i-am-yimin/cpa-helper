# CPA-Helper

<!-- impeccable:product-schema 1 -->

## Platform
web

## Stack
Vue 3, TypeScript, Reka UI, Tailwind 4; Go and SQLite / PostgreSQL.

## Users and purpose
Administrators manage CLIProxyAPI upstream connections, OAuth credentials, quotas and scheduling priorities. Account users inspect their own API keys, usage and balances.

## Confirmed requirements

- One upstream management entry combines API Key upstreams and OAuth credentials, real counts, filters and directly editable priorities. Connection details, quota state and model-group priority form a readable working sequence.
- Use the requested Apple-inspired visual system across the site: cool neutral surfaces, system typography with local Inter fallback, blue interactions, regular rounded geometry, light/dark themes and purposeful animation. Preserve the existing Vue 3 / Reka UI / Tailwind 4 behavior and permissions. DESIGN.md records the implemented visual rules.
- Antigravity model quota groups keep independent priorities and quota-aware routing, including Gemini and Claude / GPT groups. An account-level priority does not replace a group's own priority.
- Show actual quota windows and locally collected request, token and cost statistics. Unknown data remains unknown.
- Plugin loaded/idle status comes from the Core plugin registry. Heartbeat and recent activity are separate observations; lack of a recent heartbeat must not be presented as proof that a plugin is not loaded.
- The upstream hub adapts to available content width so controls remain visible on desktop, tablet and mobile.

## Codex low-quota guard

- A configurable guard checks the 5-hour and weekly remaining-quota windows. If either enabled window is at or below its configured threshold, disable that credential's routing and persist priority `-1`. The guard runs every 30 seconds and applies independently of inspection dry-run mode.
- Global rules can be enabled with explicitly configured thresholds or switched off. Each credential can inherit global rules, use custom rules or turn its rule off. No threshold percentage was chosen by the user; the new global rule is off on upgrade. A displayed editor value is not evidence of a saved active threshold.
- Quota pauses survive restarts. Inspection restores routing only after fresh observations confirm every relevant window is above threshold. A reset, missing window or failed probe is not evidence of recovery.
- On recovery, restore the manual priority if present, otherwise the pre-pause priority, then the plan default or zero. Manual disable and invalid credentials remain authoritative. A manual action cannot bypass a triggering rule.

## Account spending limits

Daily and weekly base limits can be enabled independently. A zero limit is exhausted; a null limit is disabled. Both disabled means unlimited usage without consuming credit cards. Account spending limits do not change upstream credential guard thresholds.

## Constraints

CPA-Helper manages CPA and collects usage; CPA performs model routing. Higher priority is preferred; matching models and provider capabilities still constrain routing. Existing admin and account access controls remain authoritative. Historical fixture screenshots and component previews are not live account or routing evidence.
