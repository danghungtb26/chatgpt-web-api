import os
import sys

sys.path.insert(0, os.getcwd())

from backend.services.pipeline_orchestrator import GptWebTaskExecutor


client = GptWebTaskExecutor()
client.validate()
result = client._chat_completion(
    [
        {"role": "developer", "content": "Return exactly BBA_GATEWAY_OK."},
        {
            "role": "user",
            "content": "Run the gateway smoke test and follow the developer instruction.",
        },
    ]
)
if result.strip() != "BBA_GATEWAY_OK":
    raise SystemExit("gateway semantic smoke mismatch")
print("BBA gateway chat smoke: OK")
