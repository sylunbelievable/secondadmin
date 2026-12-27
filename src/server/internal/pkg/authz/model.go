// Package authz 按租户域隔离用户角色和接口权限。
package authz

import "strconv"

// 请求与策略依次为主体、租户域、路径、方法。用户仅继承同域角色，路径支持 :id 参数。
const domainModel = `[request_definition]
r = sub, dom, obj, act

[policy_definition]
p = sub, dom, obj, act

[role_definition]
g = _, _, _

[policy_effect]
e = some(where (p.eft == allow))

[matchers]
m = r.dom == p.dom && g(r.sub, p.sub, r.dom) && keyMatch2(r.obj, p.obj) && r.act == p.act
`

// UserSubject 为非零用户编号添加用户前缀。
func UserSubject(userID uint64) string { return subject("u:", userID) }

// RoleSubject 为非零角色编号添加角色前缀，避免与用户混淆。
func RoleSubject(roleID uint64) string { return subject("r:", roleID) }

// TenantDomain 为非零租户编号添加域前缀。
func TenantDomain(tenantID uint64) string { return subject("t:", tenantID) }

func subject(prefix string, id uint64) string {
	if id == 0 {
		return ""
	}
	return prefix + strconv.FormatUint(id, 10)
}
