"""Print named test outcomes without copying request data or SQL into CI logs."""

import json
import re
import sys

required = {
    "TestCangyuanAudioSynchronousReplay",
    "TestCangyuanVideoContract",
    "TestAsyncTaskCangyuanLifecycle",
    "TestAsyncTaskCangyuanExhaustedToken",
    "TestAsyncTaskCangyuanHeterogeneousReceipt",
    "TestAsyncTaskCangyuanNativeHTTPRoute",
    "TestAsyncTaskCangyuanMixedKeyConcurrency",
    "TestAsyncTaskImageTasksEndpointPublishesOnlyAfterDurableHandoff",
    "TestImageTasksEndpointAccepts202",
    "TestRelayImageTaskSubmitPassesThroughSynchronousResponseWithoutTaskID",
    "TestDoTaskApiRequestPreservesNativeBodyFactory",
    "TestAsyncTaskCangyuanRemixUnverifiedParent",
    "TestCanvasImageTaskSubmitPreservesMultipartEdit",
}
for suite, cases in {
    "TestCangyuanAudioRejectVideoParent": ["speech", "transcription"],
    "TestCangyuanAudioDecision": ["sqlite", "mysql", "postgres"],
    "TestCangyuanAudioSubscription": ["same-period", "late-failure", "late-rejection"],
    "TestTaskAccountingMediaDispatchCrossDatabase": ["sqlite", "mysql", "postgres"],
    "TestAsyncTaskCangyuanSubscriptionRefund": ["same-period", "legacy-null-epoch", "late-failure", "late-rejection"],
    "TestAsyncTaskCangyuanOptInScope": ["ordinary-sora", "openai"],
    "TestAsyncTaskCangyuanNativeReceipts": ["sora-202", "sora-504", "openai-202", "openai-504"],
    "TestAsyncTaskCangyuanLostCredential": ["failed-true", "failed-false"],
    "TestAsyncTaskCangyuanRedirectAliases": ["generations", "remix"],
    "TestAsyncTaskCangyuanMixedRoute": ["receipt", "disconnect", "redirect", "refused", "cross-group", "direct"],
    "TestAsyncTaskCangyuanNativeRemix": [
        "legacy-auto", "keyed-multi", "unkeyed-202", "unkeyed-504", "redirect", "revoked", "dedicated", "rotated",
        "openai-200-parent-echo", "refused-parent-echo",
    ],
    "TestAsyncTaskCangyuanRemixRejectsNonVideoParent": [
        "generation-wallet", "generation-subscription", "edit", "image-action", "image-protocol", "canvas-client", "other-path",
    ],
    "TestCanvasImageTaskSubmitPreservesRequestAction": [
        "edit_path", "generation_path", "generic_default", "explicit_edit", "full_edit_action", "explicit_generation", "explicit_edit_overrides_path",
    ],
    "TestAsyncTaskCangyuanTokenRelease": ["refusal", "expired-lease", "disabled", "expired-token", "deleted"],
    "TestAsyncTaskCangyuanDispatchFence": ["native-resume", "dedicated-resume", "live"],
}.items():
    required.update(f"{suite}/{case}" for case in cases)

for database in ("sqlite", "mysql", "postgres"):
    required.add(f"TestTaskAccountingMediaDispatchCrossDatabase/{database}/mixed-crash")

passed = set()
for line in sys.stdin:
    event = json.loads(line)
    name = event.get("Test")
    action = event["Action"]
    if not name:
        continue
    if action in {"pass", "skip", "fail"}:
        print(action.upper(), name, flush=True)
        if action == "pass":
            passed.add(name)
    elif action == "output":
        location = re.match(r"\s*([\w-]+_test\.go:\d+):", event["Output"])
        if location:
            print(name, location[1])

if missing := required - passed:
    sys.exit("Missing passing evidence for " + ", ".join(sorted(missing)))
