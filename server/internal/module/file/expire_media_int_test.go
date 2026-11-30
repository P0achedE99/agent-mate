package file

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/minio/minio-go/v7"
)

// 到期清理与内容接口的门控集成测试：真实 PG + MinIO 上真跑。
// 覆盖：上传后把 created_at 回拨 8 天 → 跑清理 → 对象已删、expired_at 已写、
// expires_at/expired 正确；文档/音频不受影响；预签名与 content 返回
// 410/11309；content 的字节数、MIME、处置头与鉴权。

// fileExpiryJSON 契约 File 里保留期三个键的响应形状。
type fileExpiryJSON struct {
	ID        string     `json:"id"`
	ExpiresAt *time.Time `json:"expires_at"`
	Expired   bool       `json:"expired"`
	ExpiredAt *time.Time `json:"expired_at"`
}

// rawDo 发请求并返回原始响应（调用方关 Body），供 content 接口断言头与字节流。
func (e *testEnv) rawDo(t *testing.T, token, method, path string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, e.server.URL+path, nil)
	if err != nil {
		t.Fatalf("构造请求失败: %v", err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := e.server.Client().Do(req)
	if err != nil {
		t.Fatalf("请求 %s %s 失败: %v", method, path, err)
	}
	return res
}

// ageFile 把文件的 created_at 与 expires_at 一并回拨 8 天（模拟上传于 8 天
// 前）。过期判定以落库列 expires_at 为准（迁移 000069），只回拨 created_at
// 造不出「已到期」的行。
func (e *testEnv) ageFile(t *testing.T, fileID string) {
	t.Helper()
	if err := e.db.Exec(
		`UPDATE files SET created_at = now() - interval '8 days',
		 expires_at = now() - interval '1 day' WHERE id = ?`, fileID).Error; err != nil {
		t.Fatalf("回拨 created_at/expires_at 失败: %v", err)
	}
}

// statKey 确认对象存在与否。
func (e *testEnv) statKey(t *testing.T, key string) error {
	t.Helper()
	_, err := e.oss.StatObject(context.Background(), testBucket, key, minio.StatObjectOptions{})
	return err
}

// uploadInfo 上传并返回完整 FileInfo JSON（含保留期三个键）。
func (e *testEnv) uploadInfo(t *testing.T, token, purpose, fileName string, content []byte) fileExpiryJSON {
	t.Helper()
	status, env := e.upload(t, token, purpose, fileName, content, "/api/v1/files")
	if status != http.StatusCreated || env.Code != 0 {
		t.Fatalf("上传 %s 应 201/码0，得到 HTTP %d 码 %d（%s）", fileName, status, env.Code, env.Message)
	}
	var fx fileExpiryJSON
	if err := json.Unmarshal(env.Data, &fx); err != nil {
		t.Fatalf("data 不是 File 形状: %v", err)
	}
	if fx.ID == "" {
		t.Fatal("上传响应缺少文件 ID")
	}
	return fx
}

// TestIntegrationContentEndpoint 内容接口：鉴权、响应头、字节一致、
// disposition 参数与 404/410。
func TestIntegrationContentEndpoint(t *testing.T) {
	e := setupIntegration(t)

	pic := pngBytes(t, 5, 4)
	f := e.uploadInfo(t, e.tokA, "image", "照片 测试.png", pic)

	// 上传响应即带保留期三个键：图片用途 expires_at ≈ 上传时间 + 7 天
	if f.ExpiresAt == nil {
		t.Fatal("图片用途的 expires_at 不应为 null")
	}
	if ttl := time.Until(*f.ExpiresAt); ttl < 6*24*time.Hour || ttl > 7*24*time.Hour+time.Hour {
		t.Fatalf("expires_at 应为上传时间 + 7 天，得到 %v", ttl)
	}
	if f.Expired || f.ExpiredAt != nil {
		t.Fatalf("新上传的文件 expired 应为 false、expired_at 应为 null，得到 %v/%v", f.Expired, f.ExpiredAt)
	}

	// 缺省 inline：200，头与字节正确
	res := e.rawDo(t, e.tokA, http.MethodGet, "/api/v1/files/"+f.ID+"/content")
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("content 应 200，得到 HTTP %d", res.StatusCode)
	}
	if ct := res.Header.Get("Content-Type"); ct != "image/png" {
		t.Fatalf("Content-Type 应为文件的 MIME，得到 %q", ct)
	}
	if cl := res.Header.Get("Content-Length"); cl != strconv.Itoa(len(pic)) {
		t.Fatalf("Content-Length 应为字节数 %d，得到 %q", len(pic), cl)
	}
	if cd := res.Header.Get("Content-Disposition"); !strings.HasPrefix(cd, "inline;") {
		t.Fatalf("缺省处置应为 inline，得到 %q", cd)
	}
	if res.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatal("应有 X-Content-Type-Options: nosniff")
	}
	body, _ := io.ReadAll(res.Body)
	if !bytesEqual(body, pic) {
		t.Fatalf("content 字节不一致: 期望 %d 字节，得到 %d 字节", len(pic), len(body))
	}

	// disposition=attachment：带 filename 与 RFC 5987 的 filename*
	res2 := e.rawDo(t, e.tokA, http.MethodGet, "/api/v1/files/"+f.ID+"/content?disposition=attachment")
	defer res2.Body.Close()
	cd := res2.Header.Get("Content-Disposition")
	if !strings.HasPrefix(cd, "attachment;") || !strings.Contains(cd, "filename*=UTF-8''") {
		t.Fatalf("attachment 处置应带 filename 与 filename*，得到 %q", cd)
	}
	if !strings.Contains(cd, "%E7%85%A7%E7%89%87") { // 「照片」的百分号编码
		t.Fatalf("中文名应按 RFC 5987 编码保留，得到 %q", cd)
	}

	// 非法 disposition：422
	status, env := e.do(t, e.tokA, http.MethodGet, "/api/v1/files/"+f.ID+"/content?disposition=bogus", nil, "")
	if status != http.StatusUnprocessableEntity {
		t.Fatalf("非法 disposition 应 422，得到 HTTP %d（%s）", status, env.Message)
	}

	// 未登录：401
	status, _ = e.do(t, "", http.MethodGet, "/api/v1/files/"+f.ID+"/content", nil, "")
	if status != http.StatusUnauthorized {
		t.Fatalf("未登录应 401，得到 HTTP %d", status)
	}

	// 别人的文件：404/10004（不泄露存在性）
	status, env = e.do(t, e.tokB, http.MethodGet, "/api/v1/files/"+f.ID+"/content", nil, "")
	if status != http.StatusNotFound || env.Code != 10004 {
		t.Fatalf("别人的文件应 404/10004，得到 HTTP %d 码 %d", status, env.Code)
	}

	// 文档用途：与预签名同口径，强制 attachment + octet-stream；对话文档
	// 与媒体同进保留期体系，expires_at 有值。.html 是 document 白名单里的
	// 既有能力，这里顺带锁定「HTML 永远 attachment + octet-stream，不内联」
	txt := e.uploadInfo(t, e.tokA, "document", "note.html", []byte("<p>hi</p>"))
	if txt.ExpiresAt == nil || txt.Expired {
		t.Fatalf("对话文档 expires_at 应有值、expired 应为 false，得到 %v/%v", txt.ExpiresAt, txt.Expired)
	}
	res3 := e.rawDo(t, e.tokA, http.MethodGet, "/api/v1/files/"+txt.ID+"/content?disposition=inline")
	defer res3.Body.Close()
	if ct := res3.Header.Get("Content-Type"); ct != "application/octet-stream" {
		t.Fatalf("文档用途应强制 octet-stream，得到 %q", ct)
	}
	if cd3 := res3.Header.Get("Content-Disposition"); !strings.HasPrefix(cd3, "attachment;") {
		t.Fatalf("文档用途应强制 attachment，得到 %q", cd3)
	}
	if body3, _ := io.ReadAll(res3.Body); !bytesEqual(body3, []byte("<p>hi</p>")) {
		t.Fatalf("文档 content 字节不一致，得到 %q", string(body3))
	}
}

// TestIntegrationExpireMedia 到期清理：回拨 8 天 → 跑清理 → 对象删除、标记
// 写入、访问 410；对话文档与音频同受保留期约束；重复跑幂等。
func TestIntegrationExpireMedia(t *testing.T) {
	e := setupIntegration(t)
	ctx := context.Background()

	// 到期图片（用户 A）与同龄的对话文档、音频（都在 7 天保留期内）
	img := e.uploadInfo(t, e.tokA, "image", "old.png", pngBytes(t, 4, 3))
	txt := e.uploadInfo(t, e.tokA, "document", "old.txt", []byte("old doc"))
	wav := e.uploadInfo(t, e.tokA, "audio", "old.wav", wavBytes())
	// 未到期图片（用户 A）：清理不应碰它
	fresh := e.uploadInfo(t, e.tokA, "image", "fresh.png", pngBytes(t, 3, 2))

	e.ageFile(t, img.ID)
	e.ageFile(t, txt.ID)
	e.ageFile(t, wav.ID)

	// 清理前（已过线、未清理）：时间口径即拦截，预签名与 content 都 410
	status, env := e.do(t, e.tokA, http.MethodPost, "/api/v1/files/"+img.ID+"/url", nil, "")
	if status != http.StatusGone || env.Code != 11309 {
		t.Fatalf("过线未清理的图片取地址应 410/11309，得到 HTTP %d 码 %d（%s）", status, env.Code, env.Message)
	}
	status, env = e.do(t, e.tokA, http.MethodGet, "/api/v1/files/"+img.ID+"/content", nil, "")
	if status != http.StatusGone || env.Code != 11309 {
		t.Fatalf("过线未清理的图片 content 应 410/11309，得到 HTTP %d 码 %d", status, env.Code)
	}
	// 此刻清理标记未写（expired_at 仍为 null）——过期拦截在前、标记在后
	var preMark *time.Time
	if err := e.db.Raw(`SELECT expired_at FROM files WHERE id = ?`, img.ID).Row().Scan(&preMark); err != nil {
		t.Fatal(err)
	}
	if preMark != nil {
		t.Fatal("清理任务跑之前 expired_at 应仍为 null")
	}

	// 跑清理：先删对象、成功后标记
	if err := e.svc.RunExpireMedia(ctx); err != nil {
		t.Fatalf("清理任务不应失败: %v", err)
	}

	// 图片对象已删、标记已写
	if err := e.statKey(t, userObjectKey(testUserA, "image", img.ID, "png")); err == nil {
		t.Fatal("到期图片的对象应已删除")
	}
	var createdAt time.Time
	var expiredAt *time.Time
	if err := e.db.Raw(`SELECT created_at, expired_at FROM files WHERE id = ?`, img.ID).
		Row().Scan(&createdAt, &expiredAt); err != nil {
		t.Fatalf("查询清理标记失败: %v", err)
	}
	if expiredAt == nil {
		t.Fatal("清理后 expired_at 应已写入")
	}
	if createdAt.Add(7*24*time.Hour).Sub(*expiredAt) > time.Hour {
		t.Fatalf("清理时刻应在预计过期时刻之后一小时内，过期时刻 %v、清理时刻 %v",
			createdAt.Add(7*24*time.Hour), *expiredAt)
	}

	// 清理后元数据仍在：content 仍 410（访问闸不放开）；删除仍可用（行为不变）
	status, env = e.do(t, e.tokA, http.MethodGet, "/api/v1/files/"+img.ID+"/content", nil, "")
	if status != http.StatusGone || env.Code != 11309 {
		t.Fatalf("清理后 content 仍应 410/11309，得到 HTTP %d 码 %d", status, env.Code)
	}
	status, _ = e.do(t, e.tokA, http.MethodDelete, "/api/v1/files/"+img.ID, nil, "")
	if status != http.StatusOK {
		t.Fatalf("已过期的文件也应可删除（行为不变），得到 HTTP %d", status)
	}

	// 对话文档与音频：与图片同一口径，对象已删、标记已写、访问 410
	if err := e.statKey(t, userObjectKey(testUserA, "document", txt.ID, "txt")); err == nil {
		t.Fatal("到期对话文档的对象应已删除")
	}
	if err := e.statKey(t, userObjectKey(testUserA, "audio", wav.ID, "wav")); err == nil {
		t.Fatal("到期音频的对象应已删除")
	}
	var docMark, wavMark *time.Time
	if err := e.db.Raw(`SELECT expired_at FROM files WHERE id = ?`, txt.ID).Row().Scan(&docMark); err != nil {
		t.Fatal(err)
	}
	if err := e.db.Raw(`SELECT expired_at FROM files WHERE id = ?`, wav.ID).Row().Scan(&wavMark); err != nil {
		t.Fatal(err)
	}
	if docMark == nil || wavMark == nil {
		t.Fatalf("对话文档/音频应写清理标记，得到 %v/%v", docMark, wavMark)
	}
	status, env = e.do(t, e.tokA, http.MethodPost, "/api/v1/files/"+txt.ID+"/url", nil, "")
	if status != http.StatusGone || env.Code != 11309 {
		t.Fatalf("到期对话文档取地址应 410/11309，得到 HTTP %d 码 %d", status, env.Code)
	}

	// 未到期图片不受影响
	if err := e.statKey(t, userObjectKey(testUserA, "image", fresh.ID, "png")); err != nil {
		t.Fatalf("未到期图片的对象不应被清理: %v", err)
	}

	// 再跑一轮：幂等——已标记的不再重复处理（标记时刻不变），
	// 未到期文件仍然原样
	var markAfterFirst, markAfterSecond *time.Time
	if err := e.db.Raw(`SELECT expired_at FROM files WHERE id = ?`, txt.ID).Row().Scan(&markAfterFirst); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.RunExpireMedia(ctx); err != nil {
		t.Fatalf("重复清理应幂等: %v", err)
	}
	if err := e.db.Raw(`SELECT expired_at FROM files WHERE id = ?`, txt.ID).Row().Scan(&markAfterSecond); err != nil {
		t.Fatal(err)
	}
	if !timePtrEqual(markAfterFirst, markAfterSecond) {
		t.Fatalf("文档的清理标记不应被重复清理改动，得到 %v -> %v", markAfterFirst, markAfterSecond)
	}
	// 已删除的文件行在重跑后保持删除（不复活、不产生半截状态）
	var rows int
	if err := e.db.Raw(`SELECT count(*) FROM files WHERE id = ?`, img.ID).Row().Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 0 {
		t.Fatal("已删除的文件在重跑后应保持删除")
	}
	if err := e.statKey(t, userObjectKey(testUserA, "image", fresh.ID, "png")); err != nil {
		t.Fatalf("重跑后未到期图片的对象仍在: %v", err)
	}
}

// timePtrEqual 比较两个可空时刻（都 nil 或都非 nil 且相等）。
func timePtrEqual(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Equal(*b)
}

// TestIntegrationExpireVideoPurp video 用途同受保留期约束：登记的成片过线
// 后由清理任务删除对象并标记；上传响应带 expires_at。
func TestIntegrationExpireVideoPurp(t *testing.T) {
	e := setupIntegration(t)
	ctx := context.Background()

	// 最小 MP4（偏移 4 处的 ftyp box，与上传侧 acceptMP4 的判定一致）
	mp4 := []byte{
		0x00, 0x00, 0x00, 0x18, 'f', 't', 'y', 'p', 'i', 's', 'o', 'm',
		0x00, 0x00, 0x00, 0x02, 'i', 's', 'o', 'm', 'i', 's', 'o', '2',
	}
	vid, err := e.svc.SaveBytes(ctx, testUserA, "video", "clip.mp4", mp4)
	if err != nil {
		t.Fatalf("登记 video 用途成片应成功: %v", err)
	}
	if vid.ExpiresAt == nil {
		t.Fatal("video 用途的上传响应应带 expires_at")
	}
	if ttl := time.Until(*vid.ExpiresAt); ttl < 6*24*time.Hour || ttl > 7*24*time.Hour+time.Hour {
		t.Fatalf("expires_at 应为生成时间 + 7 天，得到 %v", ttl)
	}
	e.ageFile(t, vid.ID)
	if err := e.svc.RunExpireMedia(ctx); err != nil {
		t.Fatalf("清理任务不应失败: %v", err)
	}
	if err := e.statKey(t, userObjectKey(testUserA, "video", vid.ID, "mp4")); err == nil {
		t.Fatal("到期成片的对象应已删除")
	}
	var mark *time.Time
	if err := e.db.Raw(`SELECT expired_at FROM files WHERE id = ?`, vid.ID).Row().Scan(&mark); err != nil {
		t.Fatal(err)
	}
	if mark == nil {
		t.Fatal("到期成片的 expired_at 应已写入")
	}
	// 取地址同样 410/11309（video 与 image 同一道闸）
	status, env := e.do(t, e.tokA, http.MethodPost, "/api/v1/files/"+vid.ID+"/url", nil, "")
	if status != http.StatusGone || env.Code != 11309 {
		t.Fatalf("到期成片取地址应 410/11309，得到 HTTP %d 码 %d", status, env.Code)
	}
}

// TestIntegrationExportExpiry 导出清单带保留期信息：未过线的媒体带
// expires_at、expired_at 为 null；被清理的文件 expires_at 有值、expired_at
// 有值（清单保留并标注）。
func TestIntegrationExportExpiry(t *testing.T) {
	e := setupIntegration(t)
	ctx := context.Background()

	img := e.uploadInfo(t, e.tokA, "image", "导出.png", pngBytes(t, 3, 2))
	e.ageFile(t, img.ID)
	if err := e.svc.RunExpireMedia(ctx); err != nil {
		t.Fatalf("清理任务不应失败: %v", err)
	}

	raw, err := e.svc.ExportUserData(ctx, testUserA)
	if err != nil {
		t.Fatalf("导出不应失败: %v", err)
	}
	b, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	var rows []struct {
		ID        string     `json:"id"`
		ExpiresAt *time.Time `json:"expires_at"`
		ExpiredAt *time.Time `json:"expired_at"`
	}
	if err := json.Unmarshal(b, &rows); err != nil {
		t.Fatalf("导出清单不是合法 JSON: %v", err)
	}
	var found *struct {
		ID        string     `json:"id"`
		ExpiresAt *time.Time `json:"expires_at"`
		ExpiredAt *time.Time `json:"expired_at"`
	}
	for i := range rows {
		if rows[i].ID == img.ID {
			found = &rows[i]
		}
	}
	if found == nil {
		t.Fatal("已过期的文件应保留在导出清单里")
	}
	if found.ExpiresAt == nil || found.ExpiredAt == nil {
		t.Fatalf("被清理文件的清单项应带 expires_at 与 expired_at，得到 %v/%v",
			found.ExpiresAt, found.ExpiredAt)
	}
}

// userObjectKey 按模块规范拼对象键：<用户ID>/<用途>/<文件ID>.<扩展名>。
func userObjectKey(userID, purpose, fileID, ext string) string {
	return userID + "/" + purpose + "/" + fileID + "." + ext
}

// bytesEqual 等长且逐字节相同。
func bytesEqual(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// TestIntegrationPresignClampToLifetime 预签名地址按媒体剩余寿命截断：
// 剩余寿命短于请求有效期时，地址最长活到预计过期时刻；剩余不足最小有效期
// （60 秒）时直接按已过期返回 410，不签必然失效的地址。
func TestIntegrationPresignClampToLifetime(t *testing.T) {
	e := setupIntegration(t)

	// 剩余寿命 30 分钟：expires_in=3600 被截断到 ≈30 分钟
	short := e.uploadInfo(t, e.tokA, "image", "快到期.png", pngBytes(t, 3, 2))
	if err := e.db.Exec(
		`UPDATE files SET created_at = now() - interval '7 days' + interval '30 minutes',
		 expires_at = now() + interval '30 minutes' WHERE id = ?`,
		short.ID).Error; err != nil {
		t.Fatal(err)
	}
	status, env := e.do(t, e.tokA, http.MethodPost, "/api/v1/files/"+short.ID+"/url",
		strings.NewReader(`{"expires_in": 3600}`), "application/json")
	if status != http.StatusOK || env.Code != 0 {
		t.Fatalf("剩余 30 分钟取地址应成功，得到 HTTP %d 码 %d（%s）", status, env.Code, env.Message)
	}
	var u urlJSON
	if err := json.Unmarshal(env.Data, &u); err != nil {
		t.Fatal(err)
	}
	if ttl := time.Until(u.ExpiresAt); ttl > 31*time.Minute {
		t.Fatalf("地址有效期应被剩余寿命截断到约 30 分钟，得到 %v", ttl)
	}

	// 剩余寿命不足 60 秒：按已过期返回 410/11309
	dying := e.uploadInfo(t, e.tokA, "image", "临期.png", pngBytes(t, 3, 2))
	if err := e.db.Exec(
		`UPDATE files SET created_at = now() - interval '7 days' + interval '30 seconds',
		 expires_at = now() + interval '30 seconds' WHERE id = ?`,
		dying.ID).Error; err != nil {
		t.Fatal(err)
	}
	status, env = e.do(t, e.tokA, http.MethodPost, "/api/v1/files/"+dying.ID+"/url", nil, "")
	if status != http.StatusGone || env.Code != 11309 {
		t.Fatalf("剩余不足 60 秒应 410/11309，得到 HTTP %d 码 %d", status, env.Code)
	}
	// data 带 file_id 与 expired 标记（客户端按「已过期」处理）
	var data struct {
		FileID  string `json:"file_id"`
		Expired bool   `json:"expired"`
	}
	if err := json.Unmarshal(env.Data, &data); err != nil {
		t.Fatalf("410 的 data 不是 FileExpiredData 形状: %v（%s）", err, string(env.Data))
	}
	if data.FileID != dying.ID || !data.Expired {
		t.Fatalf("410 data 应带 file_id 与 expired:true，得到 %+v", data)
	}
}
