# Exclusive Reservations and Policy Precedence

A **Reservation** is strictly exclusive to its holder (even when an `admin` reserves the **Upstream** for a `member`), uses a `(user_id, start_at, end_at)` model so future scheduled self-reservations fit without schema changes, and is evaluated in strict 4-step precedence: (1) active manual **Reservation** (overrides both **Auto-Reserve** and the holder's own block), (2) active **Auto-Reserve**, (3) **User Access** (persistent baseline `allowed` or `blocked` plus optional timed opposite override), and (4) **Model** member access (`admin` exempt from model toggles).

## Considered Options

- **Hardcoded "Me Time" for admins only**: rejected because a generic exclusive **Reservation** with the `admin` pinned at the top of the UI covers "Me Time" in one click while also letting an admin reserve the server for any `member`.
- **Pause-only user state**: rejected because baseline plus timed opposite override costs almost no extra code and supports both temporary pauses and temporary guest passes for normally-blocked users.

## Addendum (v0.1.3)

Live usability testing showed that the two-layer baseline plus opposite-timed-override model (`Allow | Block` plus `Pause for` / `Allow for` / `Resume` / `End allow`) added visual clutter for a workflow that in practice only pauses or blocks members. User access is simplified to one flat `UserPause` state (`Off`, `2h`, `4h`, `8h`, `24h`, or `∞`), and `New models default` is removed from the main UI so `policy.default_member_access` stays strictly in declarative configuration.
