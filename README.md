# nakamise-catalog

店舗ごとの商品と、全店舗で共通のカテゴリを扱います。

商品の状態は、下書き、審査中、公開中、販売停止（運営）、販売終了の5つです。物理削除はしません。
公開中の商品を変えても再審査はしません。問題があれば、運営が販売を止めます。

- 店舗の状態は seller のイベントで受け取り、休止中と退店の店舗の商品を購入できなくします。
- 商品が変わるたびに `ProductChanged` を出します。
- 価格は税込みの円です。
- 商品には、のし、包装、名入れ、メッセージなどの選択肢を10種類まで付けられます。選ぶものと、文字を入力するものがあり、1点ごとの追加の料金を決められます。在庫は分けません。答えは order が注文に写します。
- 画像はURLだけを持ちます。画像の保存場所は、クラウドが決まってから作ります。

審査、販売停止、カテゴリの作成には、運営の役割 `product_reviewer` か `admin` が必要です。

## 開発

```sh
export TEST_DATABASE_URL=postgres://postgres:postgres@127.0.0.1:5432/postgres
make check     # 形式、静的検査、テスト
make generate  # db/ を変えたあと
```

## 起動に必要な環境変数

`DATABASE_URL`、`NATS_URL`、`AUTH_ISSUER`、`AUTH_JWKS_URL`、`AUTH_AUDIENCE`。`PORT` の既定は 8080 です。
手元での起動は [nakamise-platform](https://github.com/tsutsumi389/nakamise-platform) を使います。

## 決まり

- テーブルへの問い合わせは、必ず `shop_id` で絞ります。
- 店舗のデータを扱う操作は、最初に `authn.RequireShop` を呼びます。
- 他のサービスのDBは読みません。APIかイベントを使います。
- `db/migrations` の適用済みのファイルは変えず、新しい番号で足します。
