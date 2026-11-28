-- +goose Up
create table if not exists virtual_media (
    media_file_id varchar(255) primary key,
    provider varchar(64) not null,
    external_id varchar(255) not null,
    search_keyword varchar(255) not null default '',
    cover_url varchar(1024) not null default '',
    preferred_format varchar(16) not null default 'mp3',
    bitrate integer not null default 0,
    cached_size integer not null default 0,
    cached_at datetime,
    last_played_at datetime,
    promotion_status varchar(32) not null default 'none',
    promoted_to_id varchar(255) not null default '',
    promoted_at datetime,
    created_at datetime not null default current_timestamp,
    updated_at datetime not null default current_timestamp
);

create unique index if not exists virtual_media_provider_ext_idx
    on virtual_media (provider, external_id);

create index if not exists virtual_media_promotion_status_idx
    on virtual_media (promotion_status);
