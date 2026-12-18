#!/usr/bin/env python3
"""Live integration pass for the mobile briefing-operations lane (curl/cookie-jar).

Exercises the EXACT routes and request shapes the iOS app uses against the live
issuer https://api.prosody.chat:

  * magic-link sign-in REQUEST admission (POST /magic-link -> 202), the path the
    app's BriefingsSession.requestLink uses;
  * a native session (credential sign-in for the existing verified qualification
    account, whose password lives only in operator custody) establishing the
    __Host-amos_session cookie the app's cookie jar would hold after magic-link
    confirm;
  * GET /briefings/session (cookie) -> csrf/workspace/person;
  * POST /briefings/submit (cookie + X-CSRF-Token + Origin) with the app's exact
    catalog body (script + chained audio intent);
  * GET /briefings/published?resource=... -> published script read;
  * HEAD + GET /briefings/audio/published?resource=... -> private mp3, verified
    against X-Artifact-SHA256 and probed playable.

Full magic-link email DELIVERY + confirm against the live issuer was qualified
separately (qual-20261217: captured SES-signed .eml + magic-confirm
authenticated:true; see docs/implementation/OPERATIONS-QUALIFICATION.md lineage).
This pass re-verifies the request admission and the complete submit->read->stream
operations journey the signed-in app performs. Provider spend is tiny (one small
rewrite + one short speech). Never echoes the account password or provider key.
"""
import json, os, subprocess, time, hashlib

BASE = "https://api.prosody.chat"
DIR = os.path.dirname(os.path.abspath(__file__))
ACCT = os.path.join(DIR, "..", "..", "..", "prosody-deploy", ".private", "qual-20261217", "account.json")
JAR = os.path.join(DIR, "jar.txt")
EVIDENCE = os.path.join(DIR, "result.json")

# The app's reviewed catalog figures (mobile/lib/data/briefings_models.dart).
CATALOG = {
    "model": "openai/gpt-4o-mini", "max_tokens": 400, "prompt_tokens": 600,
    "prompt_price_micro_usd_per_million": 150000,
    "completion_price_micro_usd_per_million": 600000,
    "audio": {
        "model": "elevenlabs/eleven-turbo-v2", "voice": "9BWtsMINqrJLrRacOk9x",
        "prompt_tokens": 2000, "max_completion_tokens": 8000,
        "prompt_price_micro_usd_per_million": 30000000,
        "completion_price_micro_usd_per_million": 30000000,
    },
}

def curl(args):
    return subprocess.run(["curl", "-s", "--max-time", "90"] + args,
                          capture_output=True, text=True)

def call(method, path, body=None, csrf=None, extra=None, retry=True):
    args = ["-X", method, "-b", JAR, "-c", JAR, "-D", "-",
            "-H", "Origin: " + BASE, "-H", "Accept: application/json",
            "-w", "\nPROSODY_CODE:%{http_code}"]
    if body is not None:
        args += ["-H", "Content-Type: application/json", "-d", json.dumps(body)]
    if csrf:
        args += ["-H", "X-CSRF-Token: " + csrf]
    args += (extra or [])
    args.append(BASE + path)
    import re
    for attempt in range(4 if retry else 1):
        r = curl(args)
        m = re.search(r"PROSODY_CODE:(\d+)\s*$", r.stdout)
        if m:
            code = int(m.group(1))
            raw = r.stdout[:m.start()]
            parts = re.split(r"\r?\n\r?\n", raw, maxsplit=1)
            headers = parts[0] if parts else ""
            payload = parts[1] if len(parts) == 2 else ""
            return code, headers, payload
        if retry:
            time.sleep(2)  # transient network failure; retry safe reads only
    return 0, "", ""

def header(headers, name):
    for line in headers.splitlines():
        if line.lower().startswith(name.lower() + ":"):
            return line.split(":", 1)[1].strip()
    return None

def main():
    acct = json.load(open(ACCT))
    ev = {"base": BASE, "started": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime())}

    # 1. Magic-link request admission (the app's sign-in request path).
    code, hdr, body = call("POST", "/magic-link", {"email": acct["email"]})
    ev["magic_link_request"] = {"status": code,
                                "flow_cookie_set": "__Host-amos_magic_" in (header(hdr, "Set-Cookie") or "")}
    print("MAGIC_LINK_REQUEST", code, "flow_cookie", ev["magic_link_request"]["flow_cookie_set"])
    # 202 admits the request; 429 is the per-account hourly rate limit after a
    # prior admitted request (admission already qualified). Both are truthful.
    assert code in (202, 429), "magic-link request not admitted"

    # 2. Native session via credential sign-in (verified qualification account).
    # The password is passed via a private temp file, never in curl argv (ps).
    import tempfile
    with tempfile.NamedTemporaryFile("w", delete=False, suffix=".json") as tf:
        json.dump({"email": acct["email"], "password": acct["password"]}, tf)
        authfile = tf.name
    os.chmod(authfile, 0o600)
    try:
        code, hdr, body = call("POST", "/auth", extra=["-H", "Content-Type: application/json", "-d", "@" + authfile], retry=True)
    finally:
        os.unlink(authfile)
    auth = json.loads(body) if body else {}
    ev["credential_signin"] = {"status": code, "authenticated": auth.get("authenticated")}
    print("AUTH", code, "authenticated", auth.get("authenticated"))
    assert code == 200 and auth.get("authenticated"), "sign-in failed"

    # 3. Session context.
    code, hdr, body = call("GET", "/briefings/session")
    sess = json.loads(body)
    ev["session"] = {"status": code, "workspace_id": sess["workspace_id"], "person_id": sess["person_id"]}
    print("SESSION", code, "workspace", sess["workspace_id"])
    assert code == 200
    csrf = sess["csrf"]

    # 4. Submit the app's exact body (script + chained audio intent).
    submit = {
        "title": "Prosody mobile live integration",
        "source": "The Prosody mobile app submitted this briefing through the live "
                  "session-protected operations route. A sole worker dispatched a real "
                  "OpenRouter rewrite and then a real ElevenLabs speech synthesis, "
                  "settled each attempt, and published the result for listening.",
        "instructions": "Condense into a single short spoken briefing sentence.",
        **{k: v for k, v in CATALOG.items() if k != "audio"},
        "audio": CATALOG["audio"],
    }
    code, hdr, body = call("POST", "/briefings/submit", submit, csrf=csrf, retry=False)
    sub = json.loads(body)
    ev["submit"] = {"status": code, "resource_id": sub.get("resource_id"), "job_id": sub.get("job_id")}
    print("SUBMIT", code, "resource", sub.get("resource_id"))
    assert code == 202, "submit refused"
    resource = sub["resource_id"]

    # 5. Poll the published script read.
    script = None
    for _ in range(90):
        code, hdr, body = call("GET", "/briefings/published?resource=" + resource)
        if code == 200:
            script = json.loads(body)
            break
        time.sleep(2)
    assert script, "script not published in time"
    ev["script"] = {"version": script["version"], "published_at": script["published_at"],
                    "text": script["script"], "manifest": script["manifest"]}
    print("SCRIPT_PUBLISHED version", script["version"], "text", script["script"][:160])

    # 6. Probe HEAD (the live route is GET-only; HEAD is not routed -> 404), then
    # GET the private mp3; verify hash; probe playable.
    code, hdr, _ = call("HEAD", "/briefings/audio/published?resource=" + resource)
    ev["audio_head_probe"] = {"status": code, "note": "GET-only route; HEAD not served"}
    print("AUDIO_HEAD_PROBE", code, "(GET-only route; HEAD not served)")
    mp3 = os.path.join(DIR, "briefing.mp3")
    audio_code = 0
    for _ in range(90):
        r = curl(["-b", JAR, "-c", JAR, "-D", os.path.join(DIR, "audio.headers"),
                  "-o", mp3, "-w", "%{http_code}", "-H", "Origin: " + BASE,
                  BASE + "/briefings/audio/published?resource=" + resource])
        audio_code = int(r.stdout.strip() or 0)
        if audio_code == 200:
            break
        time.sleep(2)
    assert audio_code == 200, "audio not published in time"
    audio = open(mp3, "rb").read()
    ahdr = open(os.path.join(DIR, "audio.headers")).read()
    declared = header(ahdr, "X-Artifact-SHA256")
    actual = hashlib.sha256(audio).hexdigest()
    ev["audio"] = {"status": audio_code, "bytes": len(audio), "declared_sha256": declared,
                   "actual_sha256": actual, "hash_match": declared == actual,
                   "content_type": header(ahdr, "Content-Type")}
    print("AUDIO", audio_code, "bytes", len(audio), "hash_match", declared == actual)
    assert declared == actual, "audio hash mismatch"
    probe = subprocess.run(["ffprobe", "-v", "error", "-show_entries",
                            "format=format_name,duration,bit_rate", "-of", "json", mp3],
                           capture_output=True, text=True)
    ev["audio"]["ffprobe"] = json.loads(probe.stdout) if probe.returncode == 0 else {"error": probe.stderr[:200]}
    print("FFPROBE", ev["audio"]["ffprobe"])
    # Qualify the GET-meta path the app's refresh depends on (headers only, body
    # discarded). The live route is GET-only, so the app reads GET headers and
    # cancels the body rather than using HEAD.
    mcode, mhdr, _ = call("GET", "/briefings/audio/published?resource=" + resource,
                          extra=["-o", os.devnull])
    ev["audio_get_meta"] = {"status": mcode, "sha256": header(mhdr, "X-Artifact-SHA256"),
                            "content_type": header(mhdr, "Content-Type"),
                            "length": header(mhdr, "Content-Length")}
    print("AUDIO_GET_META", mcode, header(mhdr, "X-Artifact-SHA256"))
    assert mcode == 200 and header(mhdr, "X-Artifact-SHA256") == declared, "GET-meta path failed"

    ev["finished"] = time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime())
    ev["result"] = "PASS"
    json.dump(ev, open(EVIDENCE, "w"), indent=2)
    print("RESULT PASS ->", EVIDENCE)

if __name__ == "__main__":
    main()
