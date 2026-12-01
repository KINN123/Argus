package runnerpod

import (
	"context"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// clientSource 是 Source 的 client-go 实现（只读：pods list / events list）。
type clientSource struct {
	cs kubernetes.Interface
}

// NewClientSource 用 client-go 构造 Source；cs 为 nil 时返回 nil（= Observer 永远 disabled）。
func NewClientSource(cs kubernetes.Interface) Source {
	if cs == nil {
		return nil
	}
	return &clientSource{cs: cs}
}

func (s *clientSource) ListPods(ctx context.Context, namespace, labelSelector string) ([]corev1.Pod, error) {
	list, err := s.cs.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{LabelSelector: labelSelector})
	if err != nil {
		return nil, err
	}
	return list.Items, nil
}

func (s *clientSource) ListEvents(ctx context.Context, namespace, fieldSelector string) ([]corev1.Event, error) {
	list, err := s.cs.CoreV1().Events(namespace).List(ctx, metav1.ListOptions{FieldSelector: fieldSelector})
	if err != nil {
		return nil, err
	}
	return list.Items, nil
}
