---
title: Phone push notifications
description: Set up APNs, Firebase or UnifiedPush, choose notification categories, and confirm delivery on a phone.
sidebar:
  order: 6
---

Push notifications are optional. They can tell people when content is ready, when a request is decided, or when an administrator needs to review something.

## Enable a gateway

The server has no default gateway. Set `CANTINARR_PUSH_GATEWAY_URL` for Apple Push Notification service (APNs) or Firebase Cloud Messaging (FCM). Android can also use an administrator-approved ntfy service without a gateway or Google Play Services.

For the community relay, add this under the `cantinarr` service in your Compose file, or add the variable to its existing `environment` block:

```yaml
    environment:
      CANTINARR_PUSH_GATEWAY_URL: https://push.cantinarr.com
```

Apply the change from the directory containing your Compose file:

```sh
docker compose up -d cantinarr
```

Compose recreates the container with its updated environment. `docker compose restart` alone does not apply changes to the Compose file. If your deployment uses another container manager, edit the environment there and recreate the container while keeping its existing `/config` volume.

With no explicit key, the server enrolls automatically and keeps its issued key in the database. Keep `/config` persistent. `CANTINARR_PUSH_API_KEY` is for an intentionally pinned gateway key, and `CANTINARR_PUSH_ENROLL_TOKEN` is for a gateway that requires enrollment authorization.

Leave the gateway URL unset to disable the gateway path.

## Use ntfy on Android

Direct delivery starts off. You need HTTPS on Cantinarr and on one ntfy service reachable by both the server and the phone. The phone must trust both certificates. Cantinarr Server must trust the ntfy certificate and be able to publish to ntfy's generated UnifiedPush topics. Do not enter ntfy account credentials in Cantinarr.

1. As an administrator, open **Settings > Notifications > Push Notifications > Server settings > UnifiedPush · ntfy**. Enter the exact HTTPS origin, including a nonstandard port if needed. Omit the path and trailing slash.
2. For a private ntfy service, also enter its exact private IP. Cantinarr connects only to that address and checks TLS against the origin. For an internet service, leave the private IP empty. The connection must be direct so Cantinarr can check the resolved addresses.
3. Turn on **Allow direct delivery to ntfy** and save. Changing the service invalidates its registrations.
4. On the phone, install ntfy and configure that same service as its default server. Allow Cantinarr notifications. Open **Push Notifications > Delivery on this device**, choose **UnifiedPush**, and allow the distributor connection. Wait for **Active** and send a test.

The choice applies only to this phone. Firebase remains the default on supported Android devices. Choosing **Off** stops both routes on this device. A new route must confirm registration before replacing an active one. If verification stalls, check the ntfy default server, network, certificates, and write access to generated topics, then open Cantinarr again.

To stop direct delivery, turn off **Allow direct delivery to ntfy**. An older server binary does not understand these bindings and may still send to every gateway registration for a user. If you must downgrade the server, leave its gateway disabled until obsolete registrations have been removed from that tenant and current APNs/FCM devices have registered again.

## Review server policy

Open **Settings > Notifications > Push Notifications > Server settings** as an administrator. Allow push, then choose which categories the server may send.

These controls permit delivery. They do not override a person's opt-out. Tests also respect the relevant master switches.

## Review the recipient's settings

On the phone, allow Cantinarr notifications in the operating system. Inside Cantinarr, enable **Receive push notifications** and the desired categories.

A category can be disabled by server or account policy. Read the explanation beside the control before troubleshooting the relay.

## Receive availability alerts for your requests

In **Settings > Notifications > Push Notifications**, turn on **Only my requests** to limit phone availability alerts to movies, TV episodes, books, and music you requested in the importing library. The setting starts off, so existing accounts continue receiving enabled availability alerts from libraries they can access. If the switch is missing, update the server to a version that supports it.

Book alerts follow the requested formats, including a shared request you joined. TV alerts follow your selected seasons or requested episodes; episode following includes newly requested episodes, while stopping following leaves work already requested eligible. Several matching requests for the same import produce one alert for you.

Keep each desired availability category enabled. Server policy, your master switch, current library access, and content restrictions still apply. This choice does not change request decisions, administrator alerts, or [Discord notification settings](/integrations/discord/).

## Test delivery

Use the available self-test or administrator test, then confirm the notification appears on the actual device. A server-side accepted response only proves the send was accepted at that stage.

For prompt content notifications, also confirm [instant updates](/integrations/instant-updates/). The polling fallback checks fresh import history, including downloads that finish between polls. A temporarily empty queue after a service restart does not mean a download completed. If import history is unavailable, Cantinarr waits and retries instead of announcing existing files.

## Multiple devices and sign-out

Notification registration belongs to a device and user. Revoking a device removes its access. Signing out attempts to unregister push and always clears the local session, even if the server is offline.

If the app has been reinstalled or restored, sign in and check notification permission again. A stale device entry is not proof that the current installation is registered correctly.

## Privacy and network routing

The configured gateway receives push tokens, device identifiers, server-local user identifiers, and notification titles, bodies, and navigation data. It delivers through Apple's APNs on iOS or Google's FCM on Android. The community relay stores device registrations and delivery records that include notification titles. Its operator can read notification content; HTTPS protects transport, but this is not end-to-end encryption. See the [privacy policy](/reference/generated/privacy/) before choosing the community relay.

With UnifiedPush, Cantinarr Server encrypts the title, body and navigation data for the registered app. It publishes directly to the approved ntfy service. That service sees the topic, message timing, size and connection addresses. Its access logs or a reverse proxy can retain topic paths. The Cantinarr gateway does not receive the message.

Muting a category preserves registrations. Turning off **Receive push notifications** on Android also clears that phone's registration but remembers its delivery choice. Choosing **Off** clears this phone's alerts and registration. Managed registrations queue removal when the server is offline. Signing out of an older app attempts to unregister immediately and can fail to reach an offline server. Contact your server administrator about a remaining registration.

Gateway traffic uses the server's external transport. A self-hosted gateway on your LAN still belongs to that class. If it must bypass a proxy, use the standard proxy environment with an appropriate `NO_PROXY` entry rather than an in-app proxy that applies to all external traffic.

For a failing test, use [notification troubleshooting](/troubleshooting/notifications/).
