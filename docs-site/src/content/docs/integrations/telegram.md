---
title: Telegram notifications
description: Post request and report updates to a Telegram group, forum topic, or channel through your own bot.
sidebar:
  order: 7
---

Cantinarr can post request decisions, availability, failures, and problem-report updates to one Telegram chat through a bot you create. Posts use the same events, availability rules, and delivery history as [Discord notifications](/integrations/discord/), and work without phone push.

Every post goes to that one chat. Telegram offers nothing like Discord's personal mentions unless each Cantinarr account is linked to a Telegram account, which Cantinarr does not do. For personal alerts, people can use [phone push](/integrations/push/) or [Discord mentions](/integrations/discord/#get-personal-mentions).

If **Settings > Notifications** does not list **Telegram Notifications**, the server or app predates it. Compare both versions in **Settings > About**.

## Connect a chat

You need a Cantinarr administrator account and a Telegram account that can add a bot to the intended group or channel.

1. In Telegram, message **@BotFather**, send `/newbot`, and copy the token it returns. It looks like `123456789:ABC…`.
2. Add the bot to your group. For a channel, make the bot an administrator that can post messages.
3. For a public channel, use its `@channelname`. For a private supergroup or channel, use Telegram's **Copy Message Link** on a message. In a link starting with `https://t.me/c/1234567890/`, the chat ID is `-1001234567890`. If a basic group has no message links, use its numeric chat ID if you know it, or choose a supergroup.
4. For a forum topic, copy a message link inside that topic. In `https://t.me/c/1234567890/42/87`, `42` is the topic ID and `87` identifies the message. Leave **Topic ID** blank to post without targeting a topic.
5. In Cantinarr, open **Settings > Notifications > Telegram Notifications**.
6. Enter the **Bot token**, **Chat ID**, and optional **Topic ID**.
7. Use **Send test message** and check the chat or topic. The test uses the entered values without saving them.
8. Turn on **Send notifications to Telegram**, choose categories under **Events**, and **Save**.

For an availability-only chat, turn off **Request awaiting approval** and select only **Requested content available** before the first **Save**. Turning a category off cancels its waiting posts, and turning it on does not replay old events.

## Choose events and options

**Events** offers the same categories as Discord, from requests awaiting approval to problem-report updates. [Discord's event guide](/integrations/discord/#choose-events-and-role-mentions) explains when each one is sent. To send administrator events and availability to different places, select different categories on each destination, for example approvals on Discord and availability on Telegram.

- **Send silently** delivers posts without a notification sound.
- **Include posters** sends movie and TV posters and book covers as a photo, with the message as its caption. Book covers come from recognized Hardcover or Amazon artwork hosts and must match a format in the post. An audiobook that arrives after its ebook gets the audiobook’s cover. If no supported cover is available or Telegram rejects the image, the update is sent as text.
  Music availability posts can also include a public Cover Art Archive photo for the exact MusicBrainz release group. The update is sent as text if the album identity cannot be verified or the cover is missing, unsafe, or unavailable.
- **Grouping time** is how long availability posts wait so that episodes and formats of the same title arrive together. See [availability and grouping](#understand-availability-and-grouping).

Each message shows the event, the title, the media type, the requester, the library, the seasons, episodes, or formats that became available, and the request or report number. With an **External Address**, the title links back to Cantinarr. Link previews are off. Telegram limits captions to 1,024 characters and messages to 4,096, so a very long title or episode list ends with an ellipsis.

## Understand availability and grouping

Availability follows the requested library exactly as it does for [Discord](/integrations/discord/#understand-availability): a movie with a file, each requested book format, a complete album, or episodes within the requested TV selection. The first TV batch can wait for other requested episodes in Sonarr’s queue. Later episodes use the normal grouping time.

The first import for a title and library opens a window of the chosen **Grouping time**, from 1 to 60 minutes. Imports for the same title during that window join one post. Each destination keeps its own grouping time, so Telegram can wait 10 minutes for a season pack while Discord keeps its default of one minute.

On first setup, Telegram can use another active destination's recent observations. Otherwise, and after a reset or a period with Telegram muted, the first check of existing requests establishes a baseline without posting their files.

## Understand sharing and delivery history

Chat members can see selected media titles, media types, requester usernames, library names, and event states. Choose a chat with the intended audience.

Treat the bot token as a password: anyone who has it can post as your bot. Cantinarr stores it encrypted, never shows it again, and removes it from delivery details. Leaving the field blank keeps the saved token. **Remove bot token** forgets it and turns Telegram off.

Recent deliveries distinguish waiting, delivered, failed, cancelled, and unconfirmed posts.

- When Telegram asks Cantinarr to slow down, Telegram posts wait for the time it requests. Discord and webhook posts continue.
- If Telegram upgraded a group to a supergroup, the delivery fails and names the new chat ID. Enter it under **Chat ID** and save.
- An unconfirmed post may already have reached Telegram, so it is not sent again automatically.
- Turning Telegram off or changing the bot token, chat, or topic cancels posts waiting to send.

Telegram is an internet service, so Cantinarr reaches it through the [outbound proxy](/integrations/outbound-proxy/) when one is set. If posts are missing, follow [notification troubleshooting](/troubleshooting/notifications/#telegram-posts-are-missing).
