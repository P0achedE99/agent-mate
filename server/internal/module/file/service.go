package file

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/url"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/google/uuid"
	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/app"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// Service 是文件模块对外暴露的业务接口，供其他模块跨模块调用
// （不暴露 HTTP）。实现负责所有权校验：带 userID 的调用天然限定本人文件。
type Service interface {
	// Upload 处理 multipart 上传的文件，校验通过后落 MinIO 与元数据表。
	Upload(ctx context.Context, userID, purpose, fileName string, fh *multipart.FileHeader) (*FileInfo, error)
	// SaveBytes 把一段内存字节直接存成文件，校验规则与上传一致，
	// 供图片生成、语音合成等后续模块落盘使用。
	SaveBytes(ctx context.Context, userID, purpose, fileName string, data []byte) (*FileInfo, error)
	// Get 按 ID 取文件信息（带用户校验，非本人的文件按不存在处理）。
	Get(ctx context.Context, userID, fileID string) (*FileInfo, error)
	// Presign 生成预签名 GET 地址。expiresIn <= 0 时按用途取默认
	// （图片 1 小时、其他 10 分钟）；显式给出时限定在 [1 分钟, 24 小时]。
	Presign(ctx context.Context, userID, fileID string, expiresIn time.Duration) (*FileAccessInfo, error)
	// Delete 删除本人文件：先删元数据，再删 MinIO 对象。
	Delete(ctx context.Context, userID, fileID string) error
	// DominantColor 读取本人一张文件并提取主色（#rrggbb 小写）；解码失败
	//（含 WebP，标准库没有解码器）返回业务错误，有效像素全被过滤
	//（全透明 / 接近全白 / 接近全黑）返回空串。主题色跟随头像的提取入口
	//（dominant_color.go）。
	DominantColor(ctx context.Context, userID, fileID string) (string, error)
	// CopyAsAvatar 把本人一张文件复制成用途为 avatar 的新文件：解码后居中
	// 裁方、缩放到 512×512 重编码为 PNG（任何来源图都能落进 2MB 上限）。
	// 生成图转头像的入口（头像生成路径）。
	CopyAsAvatar(ctx context.Context, userID, srcFileID string) (*FileInfo, error)
	// ExportUserData 数据自主权：导出该用户的文件清单（不含文件本体）。
	ExportUserData(ctx context.Context, userID string) (any, error)
	// PurgeUserData 数据自主权：注销清理（删对象存储文件与文件行）。
	PurgeUserData(ctx context.Context, userID string) error
	// OpenContent 打开本人文件的内容流（契约 GET /files/{fileId}/content）：
	// 带所有权与过期校验，Body 由调用方关闭。给网页下载与安卓本地保存用，
	// 不受预签名地址有效期限制。
	OpenContent(ctx context.Context, userID, fileID string) (*FileContent, error)
	// ExpiryOf 批量取本人文件的保留期信息（预计过期时刻与清理标记）。
	// 不受过期闸拦截：已过期的文件同样返回，供消息列表补齐旧附件快照。
	ExpiryOf(ctx context.Context, userID string, fileIDs []string) (map[string]FileExpiry, error)
	// RunExpireMedia 周期任务入口（registry 登记 file.expire_media）：清理
	// 到期媒体文件的对象并写过期标记。不挂在 HTTP 上，仅供 Worker 调度。
	RunExpireMedia(ctx context.Context) error
	// MarkPersistent 把本人一个 document 文件标记为长期保留（知识库引用）：
	// 清除其预计过期时刻。知识库模块在文档入库时调用。
	MarkPersistent(ctx context.Context, userID, fileID string) error
	// ReleasePersistent 撤销长期保留（文档从知识库移除 / 换源 / 删除后）：
	// 把预计过期时刻写回 created_at + 7 天。
	ReleasePersistent(ctx context.Context, userID, fileID string) error
	// ScheduleAvatarExpiry 把本人一个 avatar 用途的文件安排进保留期（expires_at
	// 写回 created_at + 7 天）：更换头像后由 auth / agents 对被换下的旧头像调用。
	// 归属与用途在这里核对；仍被头像引用（用户头像与智能体头像、多个智能体
	// 共用同一文件）时是幂等空操作，绝不把在用的共享头像安排过期。
	ScheduleAvatarExpiry(ctx context.Context, userID, fileID string) error
	// RunAvatarOrphanSweep 周期任务入口（与 file.expire_media 同轮串跑）：把
	// 不被任何头像引用的 avatar 文件安排进保留期、仍被引用却带着保留期的行
	// 恢复长期保留（历史遗留孤儿与删除智能体留下的头像没有「被替换」的触发点，
	// 只能靠这里兜底）。引用全集由 AvatarRefSource 提供，未装配或查询失败时
	// 不清（宁保留勿误清）。不挂在 HTTP 上，仅供 Worker 调度。
	RunAvatarOrphanSweep(ctx context.Context) error
	// StorageOverview 存储概览（数据自主权，accountdata 模块经装配层调用）：
	// 额度、已用与四类别小计。
	StorageOverview(ctx context.Context, userID string) (StorageSummary, error)
	// CheckStorageHeadroom 只读额度预检（生图 / 生视频模块经装配层调用）：
	// 上游出结果并计费之前按估算体量询问「存得下吗」，超限返回 413/11310
	//（data 带已用与上限）。不写任何数据，落盘时的闸（store）保留兜底。
	CheckStorageHeadroom(ctx context.Context, userID string, estimateBytes int64) error
	// ClearStorageCategories 一键清除（硬删除对象并把 expired_at 标为现在），
	// 类别见 ClearableCategories；不可清除的类别返回 422。
	ClearStorageCategories(ctx context.Context, userID string, categories []string) (StorageClearResult, error)
}

// service 文件模块业务实现。
type service struct {
	repo *repo
	// oss 用于对象读写（内网地址）；presign 用于生成预签名地址。
	// 预签名 URL 的签名覆盖 Host 头，若客户端经外部地址访问而链接按内网
	// 地址签发，签名会校验失败——所以签名要按外部地址客户端单独签。
	oss     *minio.Client
	presign *minio.Client
	bucket  string
	log     zerolog.Logger
	// checks 是删除前的引用检查器（来源 → 检查器），装配层注入；
	// nil 或缺项时删除跳过对应来源的检查（部分单测环境）。
	checks ReferenceCheckers
	// avatarRefs 是头像引用全集的来源（users / agents 各一，见 AvatarRefSource），
	// 供 ScheduleAvatarExpiry 的共用核对与孤儿头像清理；未注入时两者都不生效
	//（宁保留勿误清，生产装配恒注入，见 registry 的 avatarRefSources）。
	avatarRefs []AvatarRefSource
	// userRepo 是数据自主权导出 / 清理用的数据访问；nil 时退回 s.repo
	//（生产路径），单测可注入假实现（见 file/export.go）。
	userRepo fileUserDataRepo
}

// NewService 用依赖容器构造服务。
func NewService(c *app.Container) Service {
	return newService(c)
}

// NewServiceWithChecks 构造带引用检查器的服务（装配层注册文件模块时用），
// 删除文件前按检查器判定 409。
func NewServiceWithChecks(c *app.Container, checks ReferenceCheckers) Service {
	s := newService(c)
	s.checks = checks
	return s
}

// NewServiceWithAvatarRefs 构造带头像引用全集来源的服务：ScheduleAvatarExpiry
// 的共用核对与孤儿头像清理（RunAvatarOrphanSweep）都依赖它。更换头像的两个
// 调用方（auth / agents 的文件网关）与 Worker 的清理任务用这个构造。
func NewServiceWithAvatarRefs(c *app.Container, refs []AvatarRefSource) Service {
	s := newService(c)
	s.avatarRefs = refs
	return s
}

// newService 是两个构造函数共用的装配逻辑。
func newService(c *app.Container) *service {
	s := &service{
		repo:   newRepo(c.DB),
		oss:    c.OSS,
		bucket: c.Bucket,
		log:    c.Logger.With().Str("module", "file").Logger(),
	}
	// 配置了外部地址且与内网地址不同，就为预签名单独建一个按外部地址
	// 签发的客户端；构造失败退回内网客户端（仅影响经外部地址的直链下载）
	if ep := c.Cfg.OSS.ExternalEndpoint; ep != "" {
		if host, secure, ok := splitEndpoint(ep); ok && host != c.Cfg.OSS.Endpoint {
			cl, err := minio.New(host, &minio.Options{
				Creds:  credentials.NewStaticV4(c.Cfg.OSS.AccessKey, c.Cfg.OSS.SecretKey, ""),
				Secure: secure,
			})
			if err != nil {
				s.log.Warn().Err(err).Msg("外部地址客户端构造失败，预签名退回内网地址")
			} else {
				s.presign = cl
			}
		}
	}
	if s.presign == nil {
		s.presign = c.OSS
	}
	return s
}

// splitEndpoint 从外部地址配置（形如 http://host:port）里拆出主机与是否 https。
func splitEndpoint(ep string) (string, bool, bool) {
	u, err := url.Parse(ep)
	if err != nil || u.Host == "" {
		return "", false, false
	}
	return u.Host, u.Scheme == "https", true
}

// Upload 实现 Service。multipart 的 FileHeader.Size 是解析时报文里
// 实际字节数，可先做大小与空文件的快速拒绝，再进统一落盘流程。
// video 用途对外上传关闭：它只给服务端生成的成片（生视频模块的
// SaveBytes）登记用，用户上传的任意视频不该占用这个命名空间。
func (s *service) Upload(ctx context.Context, userID, purpose, fileName string, fh *multipart.FileHeader) (*FileInfo, error) {
	rule, ok := purposeRuleFor(purpose)
	if !ok {
		return nil, ErrInvalidPurpose
	}
	if purpose == "video" {
		return nil, ErrInvalidPurpose.WithUserMsg(
			"video 用途只用于服务端生成的视频，不支持直接上传")
	}
	if err := checkSize(rule, fh.Size); err != nil {
		return nil, err
	}
	mf, err := fh.Open()
	if err != nil {
		return nil, errs.ErrInternal.WithDetail("打开上传文件失败: " + err.Error())
	}
	defer mf.Close()
	// ZIP 容器的 Office 文档（docx/xlsx/pptx）：中央目录可解析、条目数与解压
	// 后总量有上限（防压缩炸弹）、加密或损坏的拒绝。multipart.File 带
	// ReaderAt，中央目录可按偏移直读，不必把整个文件读进内存
	if err := checkZipContainerIfOOXML(resolveExt(fileName), mf, fh.Size); err != nil {
		return nil, err
	}
	return s.store(ctx, rule, userID, purpose, fileName, fh.Size, mf)
}

// SaveBytes 实现 Service。
func (s *service) SaveBytes(ctx context.Context, userID, purpose, fileName string, data []byte) (*FileInfo, error) {
	rule, ok := purposeRuleFor(purpose)
	if !ok {
		return nil, ErrInvalidPurpose
	}
	if err := checkSize(rule, int64(len(data))); err != nil {
		return nil, err
	}
	// ZIP 容器的 Office 文档（服务端不会生成，防御性兜底与上传同口径）
	if err := checkZipContainerIfOOXML(resolveExt(fileName), bytes.NewReader(data), int64(len(data))); err != nil {
		return nil, err
	}
	return s.store(ctx, rule, userID, purpose, fileName, int64(len(data)), bytes.NewReader(data))
}

// store 统一落盘流程：存储额度闸 → 读探测前缀 → 扩展名与内容嗅探校验 →
// 图片宽高解析与容器完整性 → 流式写 MinIO（边写边算 SHA-256）→ 写元数据表。
// 非图片用途的 reader 只被顺序读一次，全程不把文件整体读进内存；图片用途
// 因尾随字节检测需要全量字节，整读进内存（上限即用途大小上限，image 10MB
// / avatar 2MB）。
func (s *service) store(ctx context.Context, rule purposeRule, userID, purpose, fileName string, size int64, r io.Reader) (*FileInfo, error) {
	// 额度闸：所有用途（含服务端落盘的头像、图片、视频、语音）一律计入
	// 单用户 500MB 总额，超限拒绝（413/11310）
	if err := s.checkQuota(ctx, userID, size); err != nil {
		return nil, err
	}
	br := bufio.NewReader(r)

	// 探测前缀：嗅探用头 512 字节；图片用途放宽到宽高解码预算
	// （EXIF/色彩配置可达数百 KB，JPEG 的 SOF 常落在头 512 字节之外）。
	// 单独读进内存再喂给解码器，是因为解码器内部带缓冲、会多读字节，
	// 直接把网络流交给它会把多读的部分丢掉，上传对象就缺字节了。
	probeSize := sniffHeadLen
	if rule.image {
		probeSize = dimsProbeLen
	}
	if size < int64(probeSize) {
		probeSize = int(size)
	}
	probe := make([]byte, probeSize)
	n, err := io.ReadFull(br, probe)
	if err != nil && err != io.ErrUnexpectedEOF && err != io.EOF {
		return nil, errs.ErrInternal.WithDetail("读取文件头失败: " + err.Error())
	}
	probe = probe[:n]

	declaredMIME, ext, err := checkExtensionAndSniff(rule, fileName, probe)
	if err != nil {
		return nil, err
	}
	// 对象入库类型与元数据分开：非内联用途（文档等）的对象一律按
	// octet-stream 落桶——text/html、image/svg+xml 等类型经同域直链打开
	// 会在站点源下当页面/脚本执行；元数据保留声明类型供界面识别文件。
	objMIME := declaredMIME
	if !rule.inline {
		objMIME = octetStream
	}

	// 图片用途解析宽高（只读头部，不解码像素数据）
	var width, height *int
	if rule.image {
		w, h, dimErr := checkImageDims(ext, probe)
		if dimErr != nil {
			return nil, dimErr
		}
		width, height = &w, &h
	}

	fileID := idgen.NewID()
	key := fmt.Sprintf("%s/%s/%s.%s", userID, purpose, fileID, ext)

	// 图片用途整读进内存做容器完整性检测（IEND/EOI/trailer 之后不得还有
	// 多余字节、WebP 的 RIFF 长度须与实际一致，防「一张图里藏脚本」的
	// 多态文件）；其余用途流式上传：探测前缀 + 限量剩余流，边读边算哈希；
	// LimitReader 防报文实际字节数超过声明大小（双保险，正常路径
	// multipart.Size 已先拒过）
	remaining := rule.maxSize - int64(n) + 1
	var src io.Reader
	if rule.image {
		rest, rerr := io.ReadAll(io.LimitReader(br, remaining))
		if rerr != nil {
			return nil, errs.ErrInternal.WithDetail("读取上传内容失败: " + rerr.Error())
		}
		full := make([]byte, 0, len(probe)+len(rest))
		full = append(full, probe...)
		full = append(full, rest...)
		if int64(len(full)) > rule.maxSize {
			return nil, errFileTooLargeFor(rule)
		}
		if terr := checkImageTrailingBytes(ext, full); terr != nil {
			return nil, terr
		}
		// 实际字节数以读到的为准（声明大小已在 checkSize 校验过上限）
		size = int64(len(full))
		src = bytes.NewReader(full)
	} else {
		src = io.MultiReader(bytes.NewReader(probe), io.LimitReader(br, remaining))
	}
	counter := &countingReader{r: src}
	hasher := sha256.New()
	_, err = s.oss.PutObject(ctx, s.bucket, key, io.TeeReader(counter, hasher), size,
		minio.PutObjectOptions{ContentType: objMIME})
	if err != nil {
		return nil, errs.ErrInternal.WithDetail("对象写入失败: " + err.Error())
	}
	// 实际字节超过上限（声明大小不可信时才会走到）：删掉刚写的对象再拒
	if counter.n > rule.maxSize {
		s.removeQuietly(ctx, key)
		return nil, errFileTooLargeFor(rule)
	}

	now := time.Now().UTC()
	sum := hex.EncodeToString(hasher.Sum(nil))
	rec := &File{
		ID:        fileID,
		UserID:    userID,
		ObjectKey: key,
		FileName:  sanitizeFileName(fileName),
		MimeType:  declaredMIME,
		SizeBytes: counter.n,
		Purpose:   purpose,
		Width:     width,
		Height:    height,
		Sha256:    &sum,
		CreatedAt: now,
		ExpiresAt: expiryAtFor(purpose, now),
	}
	if err := s.repo.insert(ctx, rec); err != nil {
		// 元数据没写成，对象留着就是无人认领的孤儿，尽力回滚
		s.removeQuietly(ctx, key)
		return nil, errs.ErrInternal.WithDetail("文件记录写入失败: " + err.Error())
	}
	return rec.toInfo(), nil
}

// expiryAtFor 写入时的预计过期时刻：avatar 写入时不带保留期（在用头像由
// users / agents 引用、长期保留；被替换后由 ScheduleAvatarExpiry 写回保留期，
// 见 avatar_expiry.go）；其余用途（image / video / audio / document）上传
// 7 天后过期。document 被知识库引用时由 MarkPersistent 把它置回 NULL（长期保留）。
func expiryAtFor(purpose string, now time.Time) *time.Time {
	if purpose == "avatar" {
		return nil
	}
	t := now.Add(MediaRetention)
	return &t
}

// Get 实现 Service。
func (s *service) Get(ctx context.Context, userID, fileID string) (*FileInfo, error) {
	rec, err := s.getOwned(ctx, userID, fileID)
	if err != nil {
		return nil, err
	}
	return rec.toInfo(), nil
}

// Presign 实现 Service。
func (s *service) Presign(ctx context.Context, userID, fileID string, expiresIn time.Duration) (*FileAccessInfo, error) {
	rec, err := s.getOwned(ctx, userID, fileID)
	if err != nil {
		return nil, err
	}
	ttl := expiresIn
	if ttl <= 0 {
		// 未指定有效期：图片 1 小时，其他 10 分钟（任务口径）
		if rec.Purpose == "image" {
			ttl = defaultImageURLTTL
		} else {
			ttl = defaultOtherURLTTL
		}
	}
	if ttl < minURLTTL {
		ttl = minURLTTL
	}
	if ttl > maxURLTTL {
		ttl = maxURLTTL
	}
	// 媒体文件按剩余寿命截断：地址最长活到预计过期时刻（过了时刻就是 410，
	// 签一个必然失效的地址只会误导客户端）。剩余寿命不足最小有效期时直接
	// 按已过期返回 410。
	if exp := rec.expiresAt(); exp != nil {
		remain := time.Until(*exp)
		if remain < minURLTTL {
			return nil, ErrFileExpired.WithData(FileExpiredData{FileID: rec.ID, Expired: true})
		}
		if ttl > remain {
			ttl = remain
		}
	}
	// 响应头覆盖参数随查询串一起参与签名（presign 的 reqParams）：
	// 非内联用途强制 attachment + octet-stream，杜绝用户上传的 HTML/SVG
	// 经站点同源直链打开时执行脚本、窃取登录令牌；图片/音频/头像保持
	// inline 正常展示。文件名用 RFC 5987 的 filename* 形式（百分号编码），
	// 引号、换行等字符不会逃出头部语义。
	rule, ok := purposeRuleFor(rec.Purpose)
	if !ok {
		// 历史脏数据兜底：用途不认识的一律按强制下载处理
		rule = purposeRule{}
	}
	params := url.Values{}
	kind := "attachment"
	if rule.inline {
		kind = "inline"
	} else {
		params.Set("response-content-type", octetStream)
	}
	params.Set("response-content-disposition",
		kind+`; filename*=UTF-8''`+filenameStarValue(rec.FileName))
	u, err := s.presign.PresignedGetObject(ctx, s.bucket, rec.ObjectKey, ttl, params)
	if err != nil {
		return nil, errs.ErrInternal.WithDetail("预签名生成失败: " + err.Error())
	}
	return &FileAccessInfo{
		URL:            u.String(),
		ExpiresAt:      time.Now().UTC().Add(ttl),
		MediaExpiresAt: rec.expiresAt(),
	}, nil
}

// filenameStarValue 把文件名编码成 RFC 5987 ext-value 的 value 部分：
// 只保留 attr-char（字母数字与 !#$&+-.^_`|~），其余（空格、引号、单引号、
// 非 ASCII、控制字符）一律百分号编码，保证不会破坏 Content-Disposition
// 头的结构；`'` 是 charset/lang 分隔符、`*` 是参数名后缀，都不能裸放。
func filenameStarValue(name string) string {
	var b strings.Builder
	for i := 0; i < len(name); i++ {
		c := name[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
			b.WriteByte(c)
		case strings.IndexByte("!#$&+-.^_`|~", c) >= 0:
			b.WriteByte(c)
		default:
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// errRefConflict 事务内复查命中引用的内部信号（映射成 409）。
var errRefConflict = errors.New("文件引用在删除过程中被设置")

// Delete 实现 Service。文件正被头像或消息附件引用时返回 409
// （data 带引用来源清单）；先删元数据（所有权过滤），再删对象；
// 对象删除失败只记日志不回滚：残留对象可事后清理，而元数据不一致影响更大。
//
// 并发窗口的收敛：整个删除放进一个事务——先 FOR UPDATE 锁住文件行
// （串行化同一文件的并发删除），检查引用，删行，提交前再复查一次引用，
// 命中即回滚（409）。引用写入方（如设置头像）不碰 files 行，跨模块又不能
// 加外键，所以「检查通过之后、提交之前」仍有极窄的竞态窗口；复查把窗口
// 从「首查到提交」压缩到「复查到提交」。彻底消除需要外键或跨模块锁协议，
// 见审查报告。
func (s *service) Delete(ctx context.Context, userID, fileID string) error {
	var (
		key     string
		reasons []string
	)
	txErr := s.repo.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		key, reasons = "", nil
		// 锁住文件行：同时完成所有权校验与同文件并发删除的串行化
		var f File
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id = ? AND user_id = ?", fileID, userID).
			First(&f).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return errFileNotFound
		}
		if err != nil {
			return err
		}
		key = f.ObjectKey
		// 引用检查器跨模块，在外层连接上执行；命中即终止（回滚）
		reasons, err = s.referenceReasons(ctx, userID, fileID)
		if err != nil {
			return err
		}
		if len(reasons) > 0 {
			return errRefConflict
		}
		if err := tx.Where("id = ? AND user_id = ?", fileID, userID).Delete(&File{}).Error; err != nil {
			return err
		}
		// 提交前复查：删除期间刚落库的引用在此被捕获，回滚 409
		reasons, err = s.referenceReasons(ctx, userID, fileID)
		if err != nil {
			return err
		}
		if len(reasons) > 0 {
			return errRefConflict
		}
		return nil
	})
	switch {
	case txErr == nil:
	case errors.Is(txErr, errFileNotFound):
		return errs.ErrNotFound
	case errors.Is(txErr, errRefConflict):
		return ErrFileInUse.WithData(FileInUseData{Reasons: reasons})
	default:
		var be *errs.Error
		if errors.As(txErr, &be) {
			return txErr // 引用检查器的内部错误已带业务包装，不再二次包裹
		}
		return errs.ErrInternal.WithDetail("文件记录删除失败: " + txErr.Error())
	}
	s.removeQuietly(ctx, key)
	return nil
}

// referenceReasons 逐个来源检查文件引用，返回命中的来源清单
// （按 ReferenceReasons 的固定顺序）。任一检查器报内部错误即整体失败，
// 不能在引用状态不明时删文件。
func (s *service) referenceReasons(ctx context.Context, userID, fileID string) ([]string, error) {
	if len(s.checks) == 0 {
		return nil, nil
	}
	reasons := make([]string, 0, len(ReferenceReasons))
	for _, reason := range ReferenceReasons {
		chk, ok := s.checks[reason]
		if !ok {
			continue // 该来源未装配检查器（部分单测环境）：跳过
		}
		used, err := chk.Referenced(ctx, userID, fileID)
		if err != nil {
			return nil, errs.ErrInternal.WithDetail("检查文件引用失败: " + err.Error())
		}
		if used {
			reasons = append(reasons, reason)
		}
	}
	return reasons, nil
}

// getOwned 取本人文件记录。fileID 不是合法 UUID 时直接按不存在处理，
// 避免 uuid 语法错误打到数据库变成 500。已过期的文件（对话里的图片、
// 视频、语音与文档附件只保留 7 天）在此统一拦截为 410/11309：Presign、
// Get 与内容接口都经这里取记录，过期即不可访问（不等清理任务跑到）。
func (s *service) getOwned(ctx context.Context, userID, fileID string) (*File, error) {
	if _, err := uuid.Parse(fileID); err != nil {
		return nil, errs.ErrNotFound
	}
	rec, err := s.repo.getByID(ctx, fileID, userID)
	if err != nil {
		if err == errFileNotFound {
			return nil, errs.ErrNotFound
		}
		return nil, errs.ErrInternal.WithDetail("文件查询失败: " + err.Error())
	}
	if err := rec.ensureAlive(); err != nil {
		return nil, err
	}
	return rec, nil
}

// DocumentFileMeta 是文档摄取需要的最小文件元数据（含对象键）。
// 供知识库等模块经装配层读取「document」用途的源文件。
type DocumentFileMeta struct {
	ID        string
	ObjectKey string
	FileName  string
	MimeType  string
	SizeBytes int64
	Purpose   string
}

// DocumentSource 是按 ID 读取文档源文件（含对象键）的只读能力。
// knowledge 等模块经 AsDocumentSource 取用；本包的 *service 恒实现它。
type DocumentSource interface {
	// GetDocumentFile 返回本人「document」用途文件的元数据与对象键。
	// 非本人、不存在或用途不是 document 一律按不存在处理（404），
	// 不泄露存在性。
	GetDocumentFile(ctx context.Context, userID, fileID string) (DocumentFileMeta, error)
}

// GetDocumentFile 实现 DocumentSource：只读，带归属与用途过滤。
func (s *service) GetDocumentFile(ctx context.Context, userID, fileID string) (DocumentFileMeta, error) {
	rec, err := s.getOwned(ctx, userID, fileID)
	if err != nil {
		return DocumentFileMeta{}, err
	}
	// 契约：加入知识库的 file_id 必须是 purpose=document 的文件；
	// 其他用途按不存在处理（与越权同口径，不泄露文件存在性）
	if rec.Purpose != "document" {
		return DocumentFileMeta{}, errs.ErrNotFound
	}
	return DocumentFileMeta{
		ID:        rec.ID,
		ObjectKey: rec.ObjectKey,
		FileName:  rec.FileName,
		MimeType:  rec.MimeType,
		SizeBytes: rec.SizeBytes,
		Purpose:   rec.Purpose,
	}, nil
}

// AsDocumentSource 把文件服务断言成 DocumentSource（本包实现恒支持，
// 返回 nil 表示断言失败，仅防御性兜底）。
func AsDocumentSource(s Service) DocumentSource {
	ds, _ := s.(DocumentSource)
	return ds
}

// removeQuietly 尽力删除对象，失败只记日志。
// 不直接用调用方的上下文：客户端一断开请求上下文就取消，删对象的操作
// 跟着取消会留下孤儿对象。这里在保留其取值（链路追踪等）的前提下解除
// 取消联动，配 30 秒超时，让清理与请求的生死解绑。
func (s *service) removeQuietly(ctx context.Context, key string) {
	bg, cancel := context.WithTimeout(context.WithoutCancel(ctx), removeObjectTimeout)
	defer cancel()
	if err := s.oss.RemoveObject(bg, s.bucket, key, minio.RemoveObjectOptions{}); err != nil {
		s.log.Warn().Err(err).Str("key", key).Msg("MinIO 对象删除失败，残留对象需事后清理")
	}
}

// removeObjectTimeout 孤儿对象清理的最长等待；对象删除通常亚秒级完成。
const removeObjectTimeout = 30 * time.Second

// sanitizeFileName 取文件名的最后一截（兼容 / 与 \ 分隔），去掉路径干扰；
// 超过 maxFileNameLen 按字符截断（对象键用文件 ID，不受文件名影响）。
func sanitizeFileName(name string) string {
	name = strings.ReplaceAll(name, "\\", "/")
	if i := strings.LastIndex(name, "/"); i >= 0 {
		name = name[i+1:]
	}
	if name == "" {
		name = "file"
	}
	// 按 rune 截断，避免把 UTF-8 序列劈成无效字节
	if runes := []rune(name); len(runes) > maxFileNameLen {
		name = string(runes[:maxFileNameLen])
	}
	return name
}

// countingReader 计数流过的字节数，用于双保险的大小校验。
type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}
