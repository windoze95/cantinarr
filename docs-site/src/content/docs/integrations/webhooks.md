---
title: Webhooks
description: Send request and report updates as signed JSON to your own receiver or automation tool.
sidebar:
  order: 7
---

Cantinarr can send request decisions, availability, failures, and problem-report updates as JSON to one URL you choose, such as an automation tool or a service you run. Deliveries follow the [Standard Webhooks](https://www.standardwebhooks.com/) specification, so a receiver can verify them with an official library. Webhooks use the same events, availability rules, and delivery history as [Discord notifications](/integrations/discord/).

If **Settings > Notifications** does not list **Webhooks**, the server or app predates them. Compare both versions in **Settings > About**.

## Connect a receiver

You need a Cantinarr administrator account and a receiver that accepts an HTTP `POST` with a JSON body and answers with a `2xx` status.

1. Open **Settings > Notifications > Webhooks**.
2. Enter the **Webhook URL**. It must start with `http://` or `https://`. Cantinarr keeps it secret like a password, because webhook URLs often contain tokens.
3. Under **Signing secret**, use **Generate**, then copy the secret into your receiver. You can paste a `whsec_` secret that your receiver created instead. Cantinarr does not show the secret again after you save.
4. If the receiver is an internet host and the server sends internet traffic through an [outbound proxy](/integrations/outbound-proxy/), turn on **Route through the outbound proxy**. Leave it off for a receiver on your network, which Cantinarr then reaches directly.
5. Use **Send test message**. The receiver gets a `notification.test` event that uses the entered values without saving them.
6. Turn on **Send notifications to the webhook**, choose categories under **Events**, and **Save**.

Without a signing secret, Cantinarr sends no signature, and the receiver cannot tell Cantinarr's deliveries from anyone else's.

## Read the payload

Every delivery is one JSON object:

```json
{
  "type": "request.available",
  "timestamp": "2026-01-15T18:04:05Z",
  "data": {
    "title": "A title",
    "media_type": "tv",
    "units": [
      { "key": "episode:12:3401", "label": "S01E01" },
      { "key": "episode:12:3402", "label": "S01E02" }
    ],
    "requesters": ["alex"],
    "request_ids": [42],
    "library": "Shows",
    "poster_url": "https://image.tmdb.org/t/p/w500/poster.jpg",
    "ids": { "tmdb": 1234, "tvdb": 56789 },
    "url": "https://cantinarr.example.com/#/detail/tv/1234?instance_id=sonarr-1a2b3c4d"
  }
}
```

`timestamp` is the recorded event time in UTC. It and `webhook-id` stay the same on retry. Cantinarr checks access and availability again before sending, so the body can change. If no eligible request remains, it cancels the delivery. Deduplicate by `webhook-id` and verify each attempt using its own raw body.

| Field in `data` | Type | Present |
| --- | --- | --- |
| `title` | string | Request and report events |
| `media_type` | string: `movie`, `tv`, `book`, or `music` | Request and report events |
| `requesters` | array of usernames | Request events |
| `request_ids` | array of integers | Request events |
| `reporter` | string, a username | Report events when the reporter can be named |
| `issue_id` | integer | Report events |
| `library` | string | When the request names a library |
| `units` | array of objects with `key`, `label`, and, for books, `format` | `request.available` |
| `poster_url` | string | Movies and TV with artwork, a book format in the event with a cover on a recognized Hardcover or Amazon artwork host, or `request.available` for a verified music release group with a public Cover Art Archive cover |
| `ids` | object | When an external identifier is known |
| `url` | string | When **External Address** is set |

A `unit` is one thing that became available: the movie, one episode, one book format (`ebook` or `audiobook`), or a complete album. Its `key` stays the same across file upgrades.

`ids` can contain `tmdb` (movies and TV), `tvdb` (TV), `musicbrainz_release_group` (albums), and, for books, `hardcover_book`, `goodreads_work`, or `openlibrary_work`, depending on the library's metadata source. TMDB and TVDB IDs are numbers. Album and book IDs are strings, even when they contain only digits.

The payload is a stable contract. Later versions can add event types and fields, but never rename, remove, or retype existing ones. Ignore event types and fields you do not recognize.

## Event types

| `type` | Sent when |
| --- | --- |
| `request.pending` | A request is waiting for approval |
| `request.auto_approved` | A request was approved automatically |
| `request.approved` | An administrator approved a request |
| `request.denied` | An administrator denied a request |
| `request.available` | Requested content became available |
| `request.failed` | Processing needs attention: delivery retries ran out or a book import failed |
| `issue.created` | Someone reported a problem |
| `issue.comment` | A problem report has a new reply |
| `issue.resolved` | A problem report was resolved |
| `issue.reopened` | A problem report was reopened |
| `notification.test` | **Send test message** was used; `data` is empty |

[Discord's event guide](/integrations/discord/#choose-events-and-role-mentions) has the details of each category.

## Verify the signature

Each delivery carries these headers:

| Header | Value |
| --- | --- |
| `webhook-id` | A unique message ID that stays the same when a delivery is retried |
| `webhook-timestamp` | When this attempt was sent, in whole Unix seconds |
| `webhook-signature` | `v1,` followed by a base64 HMAC-SHA256 signature. Absent without a signing secret |
| `Content-Type` | `application/json` |

The signature covers `<webhook-id>.<webhook-timestamp>.<raw body>`, keyed with the base64-decoded part of the secret after `whsec_`. Verify the raw body before parsing it. This example uses the official Python library, installed with `pip install standardwebhooks`:

```python
from standardwebhooks import Webhook, WebhookVerificationError

webhook = Webhook("whsec_...")  # the signing secret you saved in Cantinarr

def handle(raw_body: bytes, headers: dict) -> None:
    try:
        event = webhook.verify(raw_body, headers)
    except WebhookVerificationError:
        return  # answer 400: not from Cantinarr, changed, or too old
    print(event["type"], event["data"].get("title", ""))
```

The library also rejects a timestamp more than five minutes from the receiver's clock, so keep the receiver's clock synchronized. Libraries for other languages are listed on the [Standard Webhooks site](https://www.standardwebhooks.com/).

## Delivery and retries

- Any `2xx` answer counts as delivered.
- A `408`, `429`, or `5xx` answer, a timeout after 10 seconds, or no answer is retried after the receiver's `Retry-After` seconds, or a minute without one. Retries keep the same `webhook-id`, so a receiver can discard a message it already processed. A delivery fails after five attempts or 24 hours. While a retry waits, later webhook deliveries wait too.
- Any other `4xx` answer fails without a retry. Cantinarr does not follow redirects, so use the final URL.
- Delivery problems never change requests or reports.

Turning webhooks off or replacing the URL cancels deliveries waiting to send. Turning a category off cancels its waiting deliveries, and turning it on does not replay old events.

Availability follows the same rules as [Discord](/integrations/discord/#understand-availability), including waiting for related Sonarr imports in the first TV batch and using the normal grouping time for later episodes. `units` still lists each episode. The **Grouping time**, from 1 to 60 minutes, decides how long the first import of a title waits for others about the same title before one delivery lists them all. Each destination keeps its own grouping time.

## Understand sharing and delivery history

The receiver gets selected media titles, media types, requester usernames, library names, external identifiers, and event states. Treat the URL and the signing secret as passwords. Cantinarr stores both encrypted, never shows them again, and keeps them out of delivery details and logs. Leaving a field blank keeps the saved value. **Remove webhook** forgets both and turns webhooks off.

Recent deliveries distinguish waiting, delivered, failed, cancelled, and unconfirmed deliveries. A delivery interrupted by a server restart is unconfirmed and is not sent again automatically. If deliveries are missing or rejected, follow [notification troubleshooting](/troubleshooting/notifications/#webhook-deliveries-are-missing-or-rejected).
