package providers

import "context"

type ReplayModel struct {
	Text string
}

func (m ReplayModel) Complete(
	ctx context.Context,
	_ Request,
) (Response, error) {
	if err := ctx.Err(); err != nil {
		return Response{}, err
	}

	response := Response{Kind: KindFinal, Text: m.Text}
	if err := ValidateResponse(response); err != nil {
		return Response{}, err
	}
	return response, nil
}

var _ Model = ReplayModel{}
