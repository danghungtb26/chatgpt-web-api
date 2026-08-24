import os
import io

from openai import OpenAI


BASE_URL = os.environ.get("SDK_BASE_URL", "http://127.0.0.1:18788/v1")
API_KEY = os.environ.get("SDK_API_KEY", "sdk-fixture-key")
EXPECTED = "fixture response"
TINY_IMAGE = "data:image/png;base64,iVBORw0KGgo="


def main() -> None:
    client = OpenAI(api_key=API_KEY, base_url=BASE_URL, max_retries=0, timeout=10.0)

    models = list(client.models.list())
    assert any(model.id == "fixture-model" for model in models), models
    assert client.models.retrieve("fixture-model").id == "fixture-model"

    chat = client.chat.completions.create(
        model="fixture-model",
        messages=[{"role": "user", "content": "hello"}],
    )
    assert chat.choices[0].message.content == EXPECTED, chat

    streamed_chat = client.chat.completions.create(
        model="fixture-model",
        messages=[{"role": "user", "content": "hello"}],
        stream=True,
    )
    chat_text = "".join(
        chunk.choices[0].delta.content or ""
        for chunk in streamed_chat
        if chunk.choices
    )
    assert chat_text == EXPECTED, chat_text

    response = client.responses.create(model="fixture-model", input="hello")
    assert response.output_text == EXPECTED, response

    image_response = client.responses.create(
        model="fixture-model",
        input=[{
            "role": "user",
            "content": [
                {"type": "input_text", "text": "inspect"},
                {"type": "input_image", "image_url": TINY_IMAGE},
            ],
        }],
        store=False,
    )
    assert image_response.output_text == EXPECTED, image_response

    generated = client.images.generate(prompt="draw a circle")
    assert len(generated.data) == 1 and generated.data[0].b64_json == "iVBORw0KGgo=", generated

    source = io.BytesIO(b"\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR")
    source.name = "source.png"
    edited = client.images.edit(image=source, prompt="add a circle")
    assert len(edited.data) == 1 and edited.data[0].b64_json == "iVBORw0KGgo=", edited

    uploaded = client.files.create(file=("notes.txt", b"FILE_SDK_OK", "text/plain"), purpose="user_data")
    assert uploaded.filename == "notes.txt" and uploaded.bytes == len(b"FILE_SDK_OK"), uploaded
    assert client.files.retrieve(uploaded.id).id == uploaded.id
    assert any(item.id == uploaded.id for item in client.files.list())
    assert client.files.content(uploaded.id).read() == b"FILE_SDK_OK"
    file_response = client.responses.create(
        model="fixture-model",
        input=[
            {"type": "input_file", "file_id": uploaded.id},
            {"role": "user", "content": [{"type": "input_text", "text": "read it"}]},
        ],
        store=False,
    )
    assert file_response.output_text == EXPECTED, file_response
    assert client.files.delete(uploaded.id).deleted is True

    continued = client.responses.create(
        model="fixture-model",
        input="continue",
        previous_response_id=response.id,
    )
    assert continued.output_text == EXPECTED, continued

    retrieved = client.responses.retrieve(response.id)
    assert retrieved.id == response.id and retrieved.output_text == EXPECTED, retrieved
    input_items = list(client.responses.input_items.list(response_id=response.id, order="asc"))
    assert len(input_items) == 1 and input_items[0].role == "user", input_items
    deleted = client.responses.delete(response.id)
    # openai-python 2.52 models this operation as no-content even though newer
    # API schemas expose the deletion confirmation object.
    assert deleted is None or (deleted.id == response.id and deleted.deleted is True), deleted

    response_stream = client.responses.create(
        model="fixture-model",
        input="hello",
        stream=True,
    )
    response_text = ""
    for event in response_stream:
        if event.type == "response.output_text.delta":
            response_text += event.delta
    assert response_text == EXPECTED, response_text


if __name__ == "__main__":
    main()
