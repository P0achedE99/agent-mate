package paginate

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

func setupQuery(query string) (*gin.Context, error) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/list?"+query, nil)
	return c, nil
}

func TestDefaults(t *testing.T) {
	c, _ := setupQuery("")
	p, err := FromQuery(c)
	if err != nil {
		t.Fatal(err)
	}
	if p.Page != 1 || p.PageSize != DefaultPageSize || p.Offset != 0 {
		t.Fatalf("默认值不对: %+v", p)
	}
}

func TestValid(t *testing.T) {
	c, _ := setupQuery("page=3&page_size=50")
	p, err := FromQuery(c)
	if err != nil {
		t.Fatal(err)
	}
	if p.Page != 3 || p.PageSize != 50 || p.Offset != 100 {
		t.Fatalf("解析不对: %+v", p)
	}
}

func TestInvalid(t *testing.T) {
	for _, q := range []string{"page=0", "page=abc", "page=-1", "page_size=0", "page_size=101", "page_size=NaN"} {
		c, _ := setupQuery(q)
		if _, err := FromQuery(c); err == nil {
			t.Fatalf("查询 %q 应报错", q)
		}
	}
}

func TestOversizeClamp(t *testing.T) {
	c, _ := setupQuery("page_size=100")
	p, err := FromQuery(c)
	if err != nil {
		t.Fatal(err)
	}
	if p.PageSize != MaxPageSize {
		t.Fatalf("page_size=100 应该合法: %+v", p)
	}
}

// 巨大页码：拒绝而不是让偏移量溢出成负数打进 SQL。
func TestFromQueryRejectsHugePage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	newCtx := func(query string) *gin.Context {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		// 每个用例独立 Context：gin 缓存查询串，复用会读到旧值
		c.Request = httptest.NewRequest(http.MethodGet, "/?"+query, nil)
		return c
	}
	if _, err := FromQuery(newCtx("page=99999999999&page_size=100")); err == nil {
		t.Fatal("超出上限的页码应被拒绝")
	}
	// 边界内最大页码可用，偏移量为正
	p, err := FromQuery(newCtx("page=1000000&page_size=100"))
	if err != nil {
		t.Fatalf("上限页码应可用: %v", err)
	}
	if p.Offset != (MaxPage-1)*MaxPageSize {
		t.Fatalf("偏移量应为正: %d", p.Offset)
	}
}
