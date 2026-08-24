import OpenAI, { toFile } from 'openai';

const baseURL = process.env.SDK_BASE_URL ?? 'http://127.0.0.1:18788/v1';
const apiKey = process.env.SDK_API_KEY ?? 'sdk-fixture-key';
const expected = 'fixture response';
const tinyImage = 'data:image/png;base64,iVBORw0KGgo=';

const client = new OpenAI({ apiKey, baseURL, maxRetries: 0, timeout: 10_000 });

const models = await client.models.list();
if (!models.data.some((model) => model.id === 'fixture-model')) {
  throw new Error(`fixture-model missing from ${JSON.stringify(models.data)}`);
}
const model = await client.models.retrieve('fixture-model');
if (model.id !== 'fixture-model') throw new Error(`unexpected model ${model.id}`);

const chat = await client.chat.completions.create({
  model: 'fixture-model',
  messages: [{ role: 'user', content: 'hello' }],
});
if (chat.choices[0]?.message?.content !== expected) {
  throw new Error(`unexpected chat response ${JSON.stringify(chat)}`);
}

const chatStream = await client.chat.completions.create({
  model: 'fixture-model',
  messages: [{ role: 'user', content: 'hello' }],
  stream: true,
});
let chatText = '';
for await (const chunk of chatStream) {
  chatText += chunk.choices[0]?.delta?.content ?? '';
}
if (chatText !== expected) throw new Error(`unexpected chat stream ${chatText}`);

const response = await client.responses.create({
  model: 'fixture-model',
  input: 'hello',
});
if (response.output_text !== expected) {
  throw new Error(`unexpected Responses output ${JSON.stringify(response)}`);
}

const continued = await client.responses.create({
  model: 'fixture-model',
  input: 'continue',
  previous_response_id: response.id,
});
if (continued.output_text !== expected) {
  throw new Error(`unexpected continued response ${JSON.stringify(continued)}`);
}

const imageResponse = await client.responses.create({
  model: 'fixture-model',
  input: [{
    role: 'user',
    content: [
      { type: 'input_text', text: 'inspect' },
      { type: 'input_image', image_url: tinyImage },
    ],
  }],
  store: false,
});
if (imageResponse.output_text !== expected) {
  throw new Error(`unexpected image response ${JSON.stringify(imageResponse)}`);
}

const generated = await client.images.generate({ prompt: 'draw a circle' });
if (generated.data.length !== 1 || generated.data[0]?.b64_json !== 'iVBORw0KGgo=') {
  throw new Error(`unexpected generated image ${JSON.stringify(generated)}`);
}
const edited = await client.images.edit({
  image: await toFile(Buffer.from('iVBORw0KGgoAAAANSUhEUg==', 'base64'), 'source.png', { type: 'image/png' }),
  prompt: 'add a circle',
});
if (edited.data.length !== 1 || edited.data[0]?.b64_json !== 'iVBORw0KGgo=') {
  throw new Error(`unexpected edited image ${JSON.stringify(edited)}`);
}
const uploaded = await client.files.create({
  file: await toFile(Buffer.from('FILE_SDK_OK'), 'notes.txt', { type: 'text/plain' }),
  purpose: 'user_data',
});
if (uploaded.filename !== 'notes.txt' || uploaded.bytes !== Buffer.byteLength('FILE_SDK_OK')) {
  throw new Error(`unexpected uploaded file ${JSON.stringify(uploaded)}`);
}
if ((await client.files.retrieve(uploaded.id)).id !== uploaded.id) throw new Error('file retrieve failed');
if (!(await client.files.list()).data.some((item) => item.id === uploaded.id)) throw new Error('file list failed');
if (await (await client.files.content(uploaded.id)).text() !== 'FILE_SDK_OK') throw new Error('file content failed');
const fileResponse = await client.responses.create({
  model: 'fixture-model',
  input: [
    { type: 'input_file', file_id: uploaded.id },
    { role: 'user', content: [{ type: 'input_text', text: 'read it' }] },
  ],
  store: false,
});
if (fileResponse.output_text !== expected) throw new Error('file response failed');
if (!(await client.files.delete(uploaded.id)).deleted) throw new Error('file delete failed');

const retrieved = await client.responses.retrieve(response.id);
if (retrieved.id !== response.id || retrieved.output_text !== expected) {
  throw new Error(`unexpected retrieved response ${JSON.stringify(retrieved)}`);
}
const inputItems = await client.responses.inputItems.list(response.id, { order: 'asc' });
if (inputItems.data.length !== 1 || inputItems.data[0]?.role !== 'user') {
  throw new Error(`unexpected input items ${JSON.stringify(inputItems.data)}`);
}
const deleted = await client.responses.delete(response.id);
if (deleted.id !== response.id || deleted.deleted !== true) {
  throw new Error(`unexpected deleted response ${JSON.stringify(deleted)}`);
}

const responseStream = await client.responses.create({
  model: 'fixture-model',
  input: 'hello',
  stream: true,
});
let responseText = '';
for await (const event of responseStream) {
  if (event.type === 'response.output_text.delta') responseText += event.delta;
}
if (responseText !== expected) throw new Error(`unexpected Responses stream ${responseText}`);
