package app

import (
	"project-yume/internal/agent"
	"project-yume/internal/service"
)

func deliveryRequestFromFinalReply(request service.DeliveryRequest, reply agent.FinalReply) service.DeliveryRequest {
	request.Reply = reply.Content
	if !reply.Structured {
		return request
	}
	request.ReplyToMessageID = reply.ReplyToMessageID
	request.Segments = make([]service.DeliverySegment, 0, len(reply.Segments))
	for _, segment := range reply.Segments {
		request.Segments = append(request.Segments, service.DeliverySegment{
			Text:     segment.Text,
			Mentions: append([]int64(nil), segment.Mentions...),
		})
	}
	return request
}
