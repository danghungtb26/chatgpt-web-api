package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/option"
	"github.com/openai/openai-go/v3/responses"
)

const expected = "fixture response"

func main() {
	baseURL := os.Getenv("SDK_BASE_URL")
	if baseURL == "" {
		baseURL = "http://127.0.0.1:18788/v1"
	}
	apiKey := os.Getenv("SDK_API_KEY")
	if apiKey == "" {
		apiKey = "sdk-fixture-key"
	}

	client := openai.NewClient(
		option.WithAPIKey(apiKey),
		option.WithBaseURL(baseURL),
	)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	chat, err := client.Chat.Completions.New(ctx, openai.ChatCompletionNewParams{
		Model: "fixture-model",
		Messages: []openai.ChatCompletionMessageParamUnion{
			openai.UserMessage("hello"),
		},
	})
	must(err)
	if got := chat.Choices[0].Message.Content; got != expected {
		panic(fmt.Sprintf("unexpected chat response %q", got))
	}

	chatStream := client.Chat.Completions.NewStreaming(ctx, openai.ChatCompletionNewParams{
		Model: "fixture-model",
		Messages: []openai.ChatCompletionMessageParamUnion{
			openai.UserMessage("hello"),
		},
	})
	var chatText string
	for chatStream.Next() {
		event := chatStream.Current()
		if len(event.Choices) != 0 {
			chatText += event.Choices[0].Delta.Content
		}
	}
	must(chatStream.Err())
	if chatText != expected {
		panic(fmt.Sprintf("unexpected chat stream %q", chatText))
	}

	response, err := client.Responses.New(ctx, responses.ResponseNewParams{
		Model: "fixture-model",
		Input: responses.ResponseNewParamsInputUnion{
			OfString: openai.String("hello"),
		},
	})
	must(err)
	if got := response.OutputText(); got != expected {
		panic(fmt.Sprintf("unexpected Responses output %q", got))
	}

	generated, err := client.Images.Generate(ctx, openai.ImageGenerateParams{Prompt: "draw a circle"})
	must(err)
	if len(generated.Data) != 1 || generated.Data[0].B64JSON != "iVBORw0KGgo=" {
		panic("unexpected generated image")
	}
	edited, err := client.Images.Edit(ctx, openai.ImageEditParams{
		Image:  openai.ImageEditParamsImageUnion{OfFile: bytes.NewReader([]byte{137, 80, 78, 71, 13, 10, 26, 10, 0, 0, 0, 13, 73, 72, 68, 82})},
		Prompt: "add a circle",
	})
	must(err)
	if len(edited.Data) != 1 || edited.Data[0].B64JSON != "iVBORw0KGgo=" {
		panic("unexpected edited image")
	}
	uploaded, err := client.Files.New(ctx, openai.FileNewParams{File: bytes.NewReader([]byte("FILE_SDK_OK")), Purpose: openai.FilePurposeUserData})
	must(err)
	if uploaded.Bytes != int64(len("FILE_SDK_OK")) {
		panic("unexpected uploaded file")
	}
	retrievedFile, err := client.Files.Get(ctx, uploaded.ID)
	must(err)
	if retrievedFile.ID != uploaded.ID {
		panic("file retrieve failed")
	}
	listedFiles, err := client.Files.List(ctx, openai.FileListParams{})
	must(err)
	if len(listedFiles.Data) == 0 {
		panic("file list failed")
	}
	contentResponse, err := client.Files.Content(ctx, uploaded.ID)
	must(err)
	contentBytes, err := io.ReadAll(contentResponse.Body)
	contentResponse.Body.Close()
	must(err)
	if string(contentBytes) != "FILE_SDK_OK" {
		panic("file content failed")
	}
	deletedFile, err := client.Files.Delete(ctx, uploaded.ID)
	must(err)
	if !deletedFile.Deleted {
		panic("file delete failed")
	}

	continued, err := client.Responses.New(ctx, responses.ResponseNewParams{
		Model:              "fixture-model",
		PreviousResponseID: openai.String(response.ID),
		Input: responses.ResponseNewParamsInputUnion{
			OfString: openai.String("continue"),
		},
	})
	must(err)
	if got := continued.OutputText(); got != expected {
		panic(fmt.Sprintf("unexpected continued response %q", got))
	}

	retrieved, err := client.Responses.Get(ctx, response.ID, responses.ResponseGetParams{})
	must(err)
	if retrieved.ID != response.ID || retrieved.OutputText() != expected {
		panic(fmt.Sprintf("unexpected retrieved response %q", retrieved.OutputText()))
	}
	inputItems, err := client.Responses.InputItems.List(ctx, response.ID, responses.InputItemListParams{Order: responses.InputItemListParamsOrderAsc})
	must(err)
	if len(inputItems.Data) != 1 {
		panic(fmt.Sprintf("unexpected input item count %d", len(inputItems.Data)))
	}
	must(client.Responses.Delete(ctx, response.ID))

	responseStream := client.Responses.NewStreaming(ctx, responses.ResponseNewParams{
		Model: "fixture-model",
		Input: responses.ResponseNewParamsInputUnion{
			OfString: openai.String("hello"),
		},
	})
	var responseText string
	for responseStream.Next() {
		event := responseStream.Current()
		responseText += event.Delta
	}
	must(responseStream.Err())
	if responseText != expected {
		panic(fmt.Sprintf("unexpected Responses stream %q", responseText))
	}
}

func must(err error) {
	if err != nil {
		panic(err)
	}
}
