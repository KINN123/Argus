// selftest.go —— values-check 的内置自检向量（--self-test）。
// 与主文件同编译单元（镜像构建 `go build values-check.go selftest.go`）；
// run_tests.sh 的 docker 模式会跑一次 --self-test 作为 PASS 断言。
package main

import (
	"errors"
	"strings"
)

type vector struct {
	name    string
	yaml    string
	want    facts
	wantErr bool // 解析器不支持/语法错误 → ok=false（run.sh 回退启发式）
}

func selfTest() error {
	vectors := []vector{
		{
			name: "块映射 service.role",
			yaml: "replicaCount: 1\nservice:\n  role: engine\n  type: ClusterIP\n  port: 80\n",
			want: facts{ServicePresent: true, ServiceRole: "engine"},
		},
		{
			// issue #303 现场：官方样例允许块序列与父键同列（dash 不缩进）。
			// 修前解析器在 "- name" 处静默收工，service/roles 全丢 → 误杀。
			name: "无缩进块序列（roles/containers 与父键同列）",
			yaml: "environment:\n" +
				"  podTemplate:\n" +
				"    spec:\n" +
				"      containers:\n" +
				"      - name: main\n" +
				"roles:\n" +
				"- name: engine\n" +
				"  http:\n" +
				"    ports:\n" +
				"    - port: 80\n" +
				"service:\n" +
				"  role: engine\n" +
				"  type: ClusterIP\n" +
				"  port: 80\n",
			want: facts{
				ServicePresent: true, ServiceRole: "engine",
				RolesPresent: true, RoleCount: 1, AnyRolePorts: true,
				HasEngineLikeRole: true,
				Roles:             []roleFacts{{Name: "engine", HasPorts: true}},
			},
		},
		{
			// 锚点/别名不在子集内：必须 ok=false（回退行级启发式），不能静默截断。
			name: "锚点/别名 → ok=false",
			yaml: "podDefaults:\n" +
				"  resources: &r\n" +
				"    cpu: '1'\n" +
				"roles:\n" +
				"  - name: engine\n" +
				"    resources: *r\n" +
				"service:\n" +
				"  role: engine\n",
			wantErr: true,
		},
		{
			name: "锚点在 service 之前 → ok=false（不静默丢 service）",
			yaml: "podDefaults:\n" +
				"  resources: &r\n" +
				"    cpu: '1'\n" +
				"service:\n" +
				"  role: engine\n",
			wantErr: true,
		},
		{
			name: "单行 flow service",
			yaml: "package_type: stack\nservice: {role: engine, type: ClusterIP, port: 80}\n",
			want: facts{ServicePresent: true, ServiceRole: "engine"},
		},
		{
			name: "roles 列表（映射条目 + http.ports + podsPerInstance）",
			yaml: "roles:\n" +
				"  - name: prefill\n" +
				"    podsPerInstance: 4\n" +
				"    http:\n" +
				"      ports:\n" +
				"        - port: 8100\n" +
				"  - name: decode\n" +
				"    podsPerInstance: 1\n",
			want: facts{
				RolesPresent: true, RoleCount: 2, AnyRolePorts: true,
				MaxPodsPerInstance: 4, HasEngineLikeRole: true,
				Roles: []roleFacts{
					{Name: "prefill", HasPorts: true, PodsPerInstance: 4},
					{Name: "decode", PodsPerInstance: 1},
				},
			},
		},
		{
			name: "块标量里的 role: 字样不参与解析（行级启发式的误判现场）",
			yaml: "service:\n" +
				"  type: ClusterIP\n" +
				"  entry: |\n" +
				"    #!/usr/bin/env bash\n" +
				"    role: fake-in-script\n" +
				"    exec vllm serve /models/x\n",
			want: facts{ServicePresent: true, ServiceRole: ""},
		},
		{
			name: "嵌套 annotations.role 不是 service.role",
			yaml: "service:\n" +
				"  type: ClusterIP\n" +
				"  annotations:\n" +
				"    role: my-annotation\n",
			want: facts{ServicePresent: true, ServiceRole: ""},
		},
		{
			name: "podDefaults.resources 声明 Ascend910",
			yaml: "podDefaults:\n" +
				"  resources:\n" +
				"    limits:\n" +
				"      huawei.com/Ascend910: 8\n" +
				"roles:\n" +
				"  - name: engine\n" +
				"    http:\n" +
				"      ports:\n" +
				"        - port: 80\n",
			want: facts{
				RolesPresent: true, RoleCount: 1, AnyRolePorts: true,
				HasEngineLikeRole: true, PodDefaultsAccelerator: true,
				Roles: []roleFacts{{Name: "engine", HasPorts: true}},
			},
		},
		{
			name: "行尾注释与引号标量",
			yaml: "service:\n" +
				"  role: \"engine\"   # 注意引号内不能有 # 号的干扰\n" +
				"  image: registry.example/x:1.0 # tag 带井号前有空白才截断\n",
			want: facts{ServicePresent: true, ServiceRole: "engine"},
		},
		{
			name: "多文档只取第一份（第二份的 service.role 不算）",
			yaml: "replicaCount: 1\n---\nservice:\n  role: second-doc\n",
			want: facts{},
		},
		{
			name:    "制表符缩进 → ok=false 回退启发式",
			yaml:    "service:\n\trole: engine\n",
			wantErr: true,
		},
	}

	for _, v := range vectors {
		got := extractFacts(v.yaml)
		if v.wantErr {
			if got.OK {
				return errors.New("[" + v.name + "] 期望解析失败（ok=false），得到 ok=true")
			}
			continue
		}
		if !got.OK {
			return errors.New("[" + v.name + "] 解析失败: " + got.Reason)
		}
		if got.ServicePresent != v.want.ServicePresent {
			return errors.New("[" + v.name + "] service_present = " + b2s(got.ServicePresent))
		}
		if got.ServiceRole != v.want.ServiceRole {
			return errors.New("[" + v.name + "] service_role = [" + got.ServiceRole + "]")
		}
		if got.RolesPresent != v.want.RolesPresent || got.RoleCount != v.want.RoleCount {
			return errors.New("[" + v.name + "] roles_present/role_count 不符")
		}
		if got.AnyRolePorts != v.want.AnyRolePorts || got.MaxPodsPerInstance != v.want.MaxPodsPerInstance {
			return errors.New("[" + v.name + "] ports/podsPerInstance 汇总不符")
		}
		if got.HasEngineLikeRole != v.want.HasEngineLikeRole || got.PodDefaultsAccelerator != v.want.PodDefaultsAccelerator {
			return errors.New("[" + v.name + "] engine 类角色/Ascend910 声明不符")
		}
		if len(got.Roles) != len(v.want.Roles) {
			return errors.New("[" + v.name + "] roles 明细条数不符")
		}
		for i, want := range v.want.Roles {
			got := got.Roles[i]
			if got != want {
				return errors.New("[" + v.name + "] roles[" + itoa(i) + "] 不符")
			}
		}
	}
	return nil
}

func b2s(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	digits := ""
	for n > 0 {
		digits = string(rune('0'+n%10)) + digits
		n /= 10
	}
	return digits
}

var _ = strings.Contains // 保留导入位（提示词向量未来用子串断言时不必改 import）
