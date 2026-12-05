// Package jmcomic 按固定上游 HTML 规则提供漫画浏览与本地阅读模型。
package jmcomic

import (
	"context"
	"fmt"
	"net/http"
	"time"
)

// Route 是用户可编辑的具名访问地址。
type Route struct {
	Name string `json:"name"` // 页面显示名称。
	URL  string `json:"url"`  // 公网 HTTPS 根地址。
}

// Config 是一次完整的客户端配置。
type Config struct {
	Routes     []Route      // 所有候选访问地址。
	CurrentURL string       // 当前手动选择的访问地址。
	Shunt      int          // 分流线路，取值一至四。
	HTTPClient *http.Client // 可注入的 HTTP 客户端，生产默认使用公网传输。
}

// Query 同时表达分类浏览和高级搜索条件。
type Query struct {
	Text        string // 搜索词，空值代表分类浏览。
	Page        int    // 从一开始的页码。
	MainTag     int    // 搜索范围，零至四分别为全部、作品、作者、标签和人物。
	Category    string // 上游分类代码。
	Subcategory string // 上游子分类代码。
	Order       string // 上游排序代码。
	Time        string // 上游时间范围代码。
}

// Page 是一个可观察的分页结果。
type Page struct {
	Items      []Album // 当前页作品。
	Number     int     // 当前页码。
	Total      int     // 可解析到的作品总数。
	TotalPages int     // 可解析到的总页数。
	HasMore    bool    // 是否存在下一页。
}

// Album 是作品及详情信息。
type Album struct {
	ID          string    `json:"id"`                    // 稳定作品编号。
	Title       string    `json:"title"`                 // 作品标题。
	Cover       string    `json:"cover,omitempty"`       // 封面地址。
	Description string    `json:"description,omitempty"` // 作品描述。
	Authors     []string  `json:"authors,omitempty"`     // 作者名称。
	Tags        []string  `json:"tags,omitempty"`        // 作品标签。
	Chapters    []Chapter `json:"chapters,omitempty"`    // 按章节序号排序的章节。
}

// Chapter 是作品中的章节入口。
type Chapter struct {
	ID     string `json:"id"`     // 章节编号。
	Title  string `json:"title"`  // 章节标题。
	Number int    `json:"number"` // 章节序号。
}

// Photo 是正文及其有序图片列表。
type Photo struct {
	AlbumID   string  // 所属作品编号。
	ChapterID string  // 当前章节编号。
	Title     string  // 当前章节标题。
	Images    []Image // 保持上游页数组顺序的图片。
}

// Image 携带不可变的图片还原参数。
type Image struct {
	URL        string   // CDN 图片地址。
	Filename   string   // 原始文件名，用于计算分段数。
	ChapterID  string   // 图片所属章节编号。
	ScrambleID int      // 上游图片切割阈值。
	session    *session // 解析该图片时的路由和 Cookie 会话。
}

// Progress 是一个作品的续读位置。
type Progress struct {
	ChapterID string    `json:"chapterId"` // 上次阅读的章节。
	Page      int       `json:"page"`      // 从一开始的图片页码。
	UpdatedAt time.Time `json:"updatedAt"` // 最后阅读时间。
}

// LibraryEntry 同时保存作品信息、收藏状态和阅读位置。
type LibraryEntry struct {
	Album    Album    `json:"album"`    // 可离线展示的作品信息。
	Favorite bool     `json:"favorite"` // 是否收藏。
	Progress Progress `json:"progress"` // 阅读进度。
}

// Service 是原生页面实际使用的漫画服务契约。
type Service interface {
	// List 加载分类或搜索分页。
	List(context.Context, Query) (Page, error)
	// Album 加载作品及章节目录。
	Album(context.Context, string) (Album, error)
	// Photo 加载章节正文元数据。
	Photo(context.Context, string) (Photo, error)
	// Image 下载并还原正文图片。
	Image(context.Context, Image) ([]byte, error)
	// Cover 下载普通封面字节。
	Cover(context.Context, string) ([]byte, error)
	// SetRoutes 完整校验并应用路由配置。
	SetRoutes([]Route, string, int) error
	// Configuration 返回当前配置副本。
	Configuration() Config
}

// Error 为每个失败边界提供稳定错误码和中文提示。
type Error struct {
	Code    string // 唯一错误场景编号。
	Message string // 可直接展示的中文信息。
}

// Error 返回不包含敏感 URL 的用户错误。
func (e *Error) Error() string { return fmt.Sprintf("[%s] %s", e.Code, e.Message) }

// failure 创建有明确场景的错误。
func failure(code, message string) error { return &Error{Code: code, Message: message} }

// DefaultRoutes 返回独立副本，页面编辑不会修改默认值。
func DefaultRoutes() []Route {
	return []Route{{Name: "主访问地址", URL: "https://comic18j-fufi.com"}, {Name: "备用访问地址1", URL: "https://hgai49.com"}, {Name: "备用访问地址2", URL: "https://sdbc.dfyywnzli.cc"}, {Name: "备用访问地址3", URL: "https://huangguo88.pages.dev"}}
}

// PublicationURL 是用户手动获取备用中转地址的入口。
const PublicationURL = "https://jm-uu.cc/3YeBdF"
