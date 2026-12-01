---
title: Notifications that do not arrive
description: Check the server, account, device, and event independently.
sidebar:
  order: 7
---

## Start with a test notification

Use the appropriate Cantinarr self-test or administrator test, then inspect the actual phone. If a test works but a content alert does not, the event or category is the next place to investigate.

## Check the four delivery gates

1. **Delivery service:** for APNs or Firebase, the server can reach the configured gateway. For UnifiedPush, check that the approved ntfy service is reachable, the distributor is listening, and **Delivery on this device** shows **Active**.
2. **Server policy:** push and the relevant category are allowed.
3. **User preference:** this person has enabled receiving push and that category.
4. **Device:** the app is signed in, registered, and allowed notifications by the operating system.

Master switches apply to tests too. A muted test is not evidence of a broken relay. Read the setting's explanation when a category is unavailable.

## A title became available without an alert

Check the relevant instance's **Instant updates**. Small ebook downloads can finish between polls, making a working webhook especially useful.

Confirm the title and format changed in the intended library and the event category is enabled for that recipient. An ebook import does not prove the audiobook is ready.

If **Only my requests** is on under **Push Notifications**, confirm that this person requested the title in that library and the arriving book format, TV season, or episode matches their request. Another household member's request alone does not qualify. This preference does not change Discord delivery.

## An old device receives alerts

Review **Connected Devices** and revoke the old device if it should no longer have access. A phone reinstall can require fresh sign-in and notification permission.

## A self-hosted relay cannot be reached

Gateway traffic uses the external transport even when the gateway is on the LAN. A saved in-app outbound proxy has no bypass list. Use the environment-variable proxy path with a suitable `NO_PROXY` entry for that deployment.

## Discord posts or mentions are missing

In **Discord Notifications > Server Discord Notifications**, use **Send test message**, then check the target channel or thread. This test does not save, enable, or mention anyone.

Check **Send notifications to Discord** and the relevant category under **Events**. For a personal ping, also enable **Allow Discord mentions**, then save **Mention me in Discord**, your numeric user IDs, and event choices on the personal page. Use **Test my mentions** and check Discord server/channel notification settings.

Availability requires a successful library read and the requested content in the selected library. Availability posts wait for the destination's **Grouping time**, one minute by default; albums must be complete. Existing files establish a baseline when availability is enabled and are not announced. Read recent deliveries and any warning about a library that cannot be read or a TV match that needs attention in **Request Defaults > TV matches**. An **unconfirmed** send is not resent automatically because it may already have posted.

## Telegram posts are missing

If Discord, Telegram, or webhook settings show **Reset and disable**, the stored settings cannot be read. Confirm the reset to forget that destination's credentials and cancel its waiting posts. You can then enter the settings again. Other destinations keep their settings and delivery history.

In **Settings > Notifications > Telegram Notifications**, use **Send test message**, then check the chat or topic. The test does not save or enable anything. If it fails, its result names the reason:

- **Telegram refused the bot token** means the token was mistyped or revoked. Copy it again from @BotFather.
- **chat not found** or **not a member** means the bot is not in that chat or the chat ID is wrong. Add the bot to the group, or make it an administrator of the channel. Group and supergroup IDs are negative.
- **message thread not found** means the topic ID does not belong to that group.
- A group that Telegram upgraded to a supergroup has a new chat ID, which the delivery names.
- **Delivery unconfirmed** means the server could not reach Telegram. Telegram requests use the [outbound proxy](/integrations/outbound-proxy/) when one is set, so check the proxy and the server's internet access.

If the test arrives but updates do not, check **Send notifications to Telegram** and the category under **Events**. Availability posts wait for the **Grouping time**. When Telegram asks Cantinarr to slow down, posts stay waiting in recent deliveries until the time it requested.

## Webhook deliveries are missing or rejected

On **Settings > Notifications > Webhooks**, use **Send test message** and watch the receiver. A test that the receiver rejects as unverified usually means the receiver holds a different signing secret. Generate a new one, copy it into the receiver, and save. Official libraries also reject a timestamp more than five minutes from the receiver's clock.

- **The webhook could not be reached** means no answer arrived. Check the URL and that the server can reach the receiver. Turn **Route through the outbound proxy** on only for an internet host.
- **The webhook answered HTTP** with `408`, `429`, or a `5xx` status is retried automatically.
- **The webhook refused the message** with another `4xx` status is not retried. Fix the receiver or the URL. Redirects are not followed, so use the final URL.
- A receiver can see the same delivery twice after a timeout. Retries keep the same `webhook-id`, so discard a message already processed.

Remove webhook URLs, bot tokens, signing secrets, and device tokens from any screenshots or support reports. See [Discord setup](/integrations/discord/), [Telegram setup](/integrations/telegram/), [webhooks](/integrations/webhooks/), and [push setup](/integrations/push/).
