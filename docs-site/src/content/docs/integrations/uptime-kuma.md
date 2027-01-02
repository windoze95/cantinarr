---
title: Server status with Uptime Kuma
description: Show everyone which services work and which maintenance is under way, from an Uptime Kuma status page.
sidebar:
  order: 9
---

Connect an [Uptime Kuma](https://github.com/louislam/uptime-kuma) status page and everyone who signs in to Cantinarr can see what works right now, which incidents you posted, and which maintenance is under way. You keep managing monitors, incidents, and maintenance in Uptime Kuma. Cantinarr only reads them.

## Prepare the status page

In Uptime Kuma, open **Status Pages** and create or choose a page. Add the monitors people should know about and give them names your users recognize. The page must be published. Its address ends in `/status/` and the page's name, such as `http://uptime-kuma:3001/status/home`.

Everything on that page becomes visible to every Cantinarr account, so leave out monitors that are only meant for you.

## Add Uptime Kuma

Open **Settings > Add Instance > Uptime Kuma**. Enter the full address of the status page, not the Uptime Kuma dashboard. A status page has no sign-in, so there is no API key. Test and save.

Cantinarr's server reads the page. The address can be one that only your server reaches, and only administrators can see it. With several Uptime Kuma instances, the default one is shown.

## What people see

- **Server status** in the menu, with a colored dot for the overall state. It opens a screen with the maintenance, your messages about the server, and every service on the page.
- **A line above Discover** when there is something to know: first a service that is not working, then maintenance, then an incident you posted. Nothing appears when everything works.

Closing an incident hides it above Discover on that device. It stays on the Server status screen, and an edited incident appears again. An outage or maintenance cannot be closed; it disappears when it is over.

To explain a problem, use **Create Incident** on the status page in Uptime Kuma. Links work. Other Markdown is shown as plain text.

## Refresh

The app reads the status every minute while it is on screen. When it cannot reach your server, it shows the last status for up to three minutes. Several people looking at the same time share one read of Uptime Kuma. A service can take a moment longer to change, because Uptime Kuma checks at its own interval and may retry before it reports an outage.

## When the status is missing or unknown

- **No Server status in the menu:** no Uptime Kuma instance is connected, or the server is older than this feature.
- **Status unknown:** Cantinarr cannot read the page. Check that the server can reach the address, that the page is still published, and that its name has not changed. A page behind a sign-in cannot be read.
- **A service says Unknown:** Uptime Kuma has no result for that monitor yet.

An unreadable page is never shown as working or as an outage.

Uptime Kuma support may be newer than your stable server. Check [versions and channels](/install/updates/) if the service type is missing.
