# changedetection.io on Servera

Watch web pages for changes and get notified by email, ntfy or a webhook, with a headless browser for pages that need JavaScript.

- Category: Monitoring
- License: Apache-2.0
- Website: https://changedetection.io
- Template: https://github.com/servera-build/servera/tree/main/templates/changedetection
- Deployed and checked on a test server every night.

## What it creates

- changedetection.io: on its own domain (`ghcr.io/dgtlmoon/changedetection.io:0.71.4`)
- Browserless: private (`ghcr.io/browserless/chromium:v2.66.1`)

Generated for it: CHANGEDETECTION_PASSWORD.

## The first sign-in

The generated CHANGEDETECTION_PASSWORD, on the sign-in page. It is read at each start, so change the variable and redeploy. Add notification URLs (ntfy, email, a webhook) in Settings; the ntfy template makes a server for them. Pages that need JavaScript are fetched through the Browserless service; without one, watches still check plain pages. Watches and their history stay on the volume.

## Start it

On a Servera installation: New Project → Template → changedetection.io, or `servera add -t changedetection`.
